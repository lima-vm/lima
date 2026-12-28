// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package networks

import (
	_ "embed"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"github.com/goccy/go-yaml"
	"github.com/sirupsen/logrus"

	"github.com/lima-vm/lima/v2/pkg/limatype/dirnames"
	"github.com/lima-vm/lima/v2/pkg/limatype/filenames"
	"github.com/lima-vm/lima/v2/pkg/templatestore"
	"github.com/lima-vm/lima/v2/pkg/textutil"
	"github.com/lima-vm/lima/v2/pkg/usrlocal"
)

// defaultConfigTemplate is the embedded fallback copy of
// templates/networks.TEMPLATE.yaml (installed from pkg/networks/networks.TEMPLATE.yaml).
// It is only used when the template file cannot be found in any template
// directory on disk.
//
//go:embed networks.TEMPLATE.yaml
var defaultConfigTemplate string

// defaultConfigTemplateString returns the networks config template to use:
// the copy found in the template directories on disk, if any, otherwise the
// embedded copy.
func defaultConfigTemplateString() (string, error) {
	b, err := templatestore.ReadOptional(filenames.NetworksTemplate)
	if err != nil {
		return "", err
	}
	if len(b) > 0 {
		return string(b), nil
	}
	return defaultConfigTemplate, nil
}

type defaultConfigTemplateArgs struct {
	SocketVMNet      string // macOS: "/opt/socket_vmnet/bin/socket_vmnet"
	VarRun           string
	Sudoers          string
	Group            string
	BridgedInterface string
}

// socketVMNetPath returns the path of the installed socket_vmnet binary, or the
// hard-coded pre-v0.14 location when it is not installed.
func socketVMNetPath() (string, error) {
	candidates := []string{
		"/opt/socket_vmnet/bin/socket_vmnet", // the hard-coded path before v0.14
		"socket_vmnet",
		"/usr/local/opt/socket_vmnet/bin/socket_vmnet",    // Homebrew (Intel)
		"/opt/homebrew/opt/socket_vmnet/bin/socket_vmnet", // Homebrew (ARM)
	}
	for _, candidate := range candidates {
		if p, err := exec.LookPath(candidate); err == nil {
			return filepath.EvalSymlinks(p)
		} else if errors.Is(err, exec.ErrNotFound) || errors.Is(err, os.ErrNotExist) {
			logrus.WithError(err).Debugf("Failed to look up socket_vmnet path %#q", candidate)
		} else {
			logrus.WithError(err).Warnf("Failed to look up socket_vmnet path %#q", candidate)
		}
	}
	return candidates[0], nil
}

// defaultGroup returns the group that is allowed to run the network helper via
// sudo: "admin" on macOS, and the distribution's admin group on Linux.
func defaultGroup() string {
	if runtime.GOOS != "linux" {
		return "admin"
	}
	for _, name := range []string{"sudo", "wheel"} {
		if _, err := user.LookupGroup(name); err == nil {
			return name
		}
	}
	return "root"
}

func defaultConfigBytes() ([]byte, error) {
	args := defaultConfigTemplateArgs{
		VarRun:           "/private/var/run/lima",
		Sudoers:          "/private/etc/sudoers.d/lima",
		Group:            defaultGroup(),
		BridgedInterface: "en0",
	}
	switch runtime.GOOS {
	case "darwin":
		var err error
		if args.SocketVMNet, err = socketVMNetPath(); err != nil {
			return nil, err
		}
	case "linux":
		args.VarRun = "/run/lima"
		args.Sudoers = "/etc/sudoers.d/lima"
		// Lima never enslaves a physical interface, so this must be an existing bridge.
		args.BridgedInterface = "br0"
	}
	tmpl, err := defaultConfigTemplateString()
	if err != nil {
		return nil, err
	}
	return textutil.ExecuteTemplate(tmpl, args)
}

func fillDefaults(cfg Config) (Config, error) {
	usernetFound := false
	if cfg.Networks == nil {
		cfg.Networks = make(map[string]Network)
	}
	for nw := range cfg.Networks {
		if cfg.Networks[nw].Mode == ModeUserV2 && cfg.Networks[nw].Gateway != nil {
			usernetFound = true
		}
	}
	if !usernetFound {
		defaultCfg, err := DefaultConfig()
		if err != nil {
			return cfg, err
		}
		cfg.Networks[ModeUserV2] = defaultCfg.Networks[ModeUserV2]
	}
	return cfg, nil
}

func DefaultConfig() (Config, error) {
	var cfg Config
	b, err := defaultConfigBytes()
	if err != nil {
		return cfg, err
	}
	err = yaml.UnmarshalWithOptions(b, &cfg, yaml.Strict())
	if err != nil {
		return cfg, err
	}
	return cfg, nil
}

var cache struct {
	sync.Once
	cfg Config
	err error
}

func ConfigFile() (string, error) {
	cfgDir, err := dirnames.LimaConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(cfgDir, filenames.NetworksConfig), nil
}

// loadCache loads the _config/networks.yaml file into the cache.
func loadCache() {
	cache.Do(func() {
		var cfgFile string
		cfgFile, cache.err = ConfigFile()
		if cache.err != nil {
			return
		}
		_, cache.err = os.Stat(cfgFile)
		if cache.err != nil {
			if !errors.Is(cache.err, os.ErrNotExist) {
				return
			}
			cfgDir := filepath.Dir(cfgFile)
			cache.err = os.MkdirAll(cfgDir, 0o755)
			if cache.err != nil {
				cache.err = fmt.Errorf("could not create %#q directory: %w", cfgDir, cache.err)
				return
			}
			var b []byte
			b, cache.err = defaultConfigBytes()
			if cache.err != nil {
				return
			}
			cache.err = os.WriteFile(cfgFile, b, 0o644)
			if cache.err != nil {
				return
			}
		}
		var b []byte
		b, cache.err = os.ReadFile(cfgFile)
		if cache.err != nil {
			return
		}
		cache.err = yaml.Unmarshal(b, &cache.cfg)
		if cache.err != nil {
			cache.err = fmt.Errorf("cannot parse %#q: %w", cfgFile, cache.err)
			return
		}
		var strictCfg Config
		if strictErr := yaml.UnmarshalWithOptions(b, &strictCfg, yaml.Strict()); strictErr != nil {
			// Allow non-existing YAML fields, as a cfg created with Lima < v0.22 contains `vdeSwitch` and `vdeVMNet`.
			// These fields were removed in Lima v0.22.
			logrus.WithError(strictErr).Warn("Non-strict YAML is deprecated and will be unsupported in a future version of Lima: " + cfgFile)
		}
		cache.cfg, cache.err = fillDefaults(cache.cfg)
		if cache.err != nil {
			cache.err = fmt.Errorf("cannot fill default %#q: %w", cfgFile, cache.err)
		}
	})
}

// LoadConfig returns the network cfg from the _config/networks.yaml file.
func LoadConfig() (Config, error) {
	loadCache()
	return cache.cfg, cache.err
}

// Sock returns a socket_vmnet socket.
func Sock(name string) (string, error) {
	loadCache()
	if cache.err != nil {
		return "", cache.err
	}
	if err := cache.cfg.Check(name); err != nil {
		return "", err
	}
	if cache.cfg.Paths.SocketVMNet == "" {
		return "", errors.New("socketVMNet is not set")
	}
	return cache.cfg.Sock(name), nil
}

// IsUsernet returns true if the given network name is a usernet network.
// It return false if the cache cannot be loaded or the network is not defined.
func IsUsernet(name string) bool {
	loadCache()
	if cache.err != nil {
		return false
	}
	isUsernet, err := cache.cfg.Usernet(name)
	if err != nil {
		return false
	}
	return isUsernet
}

func limaPrivilegedNetPath() (string, error) {
	dirs, err := usrlocal.LibexecLima()
	if err != nil {
		return "", err
	}
	if len(dirs) == 0 {
		return "", errors.New("could not find the libexec/lima directory")
	}
	path := filepath.Join(dirs[0], privilegedSubdir, LimaPrivilegedNet)
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("path %#q is not an absolute path", path)
	}
	if strings.ContainsAny(path, " \t\r\n\v\f") {
		return "", fmt.Errorf("path %#q contains whitespace", path)
	}
	if strings.ContainsAny(path, `,=:#!"\*?[]`) {
		return "", fmt.Errorf("path %#q contains sudoers metacharacters", path)
	}
	return path, nil
}
