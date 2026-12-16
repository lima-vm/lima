// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package osutil

import (
	"context"
	"fmt"
	"maps"
	"net"
	"os/exec"
	"strings"
	"sync"

	"github.com/sirupsen/logrus"

	"github.com/lima-vm/lima/v2/pkg/sysprof"
)

func DNSAddresses() ([]string, error) {
	nwData, err := sysprof.NetworkData()
	if err != nil {
		return nil, err
	}
	var addresses []string
	// Return DNS addresses from the first interface that has an IPv4 address.
	// The networks are in service order already.
	for _, nw := range nwData {
		if len(nw.IPv4.Addresses) > 0 {
			addresses = nw.DNS.ServerAddresses
			break
		}
	}
	return addresses, nil
}

func proxyURL(proxy string, port any) string {
	if strings.Contains(proxy, "://") {
		if portNumber, ok := port.(float64); ok && portNumber != 0 {
			proxy = fmt.Sprintf("%s:%.0f", proxy, portNumber)
		} else if portString, ok := port.(string); ok && portString != "" {
			proxy = fmt.Sprintf("%s:%s", proxy, portString)
		}
	} else {
		if portNumber, ok := port.(float64); ok && portNumber != 0 {
			proxy = net.JoinHostPort(proxy, fmt.Sprintf("%.0f", portNumber))
		} else if portString, ok := port.(string); ok && portString != "" {
			proxy = net.JoinHostPort(proxy, portString)
		}
		proxy = "http://" + proxy
	}
	return proxy
}

// ProxySettings returns the proxy settings of the primary network service.
// It reads them with scutil, which takes ~10ms, rather than system_profiler, which takes ~150-250ms
// and delays every instance start. The result is read once per process, as the host agent
// needs it more than once while it starts.
func ProxySettings() (map[string]string, error) {
	env, err := proxySettings()
	return maps.Clone(env), err
}

var proxySettings = sync.OnceValues(func() (map[string]string, error) {
	// Not using `scutil --proxy`, as it omits the FTP proxy since macOS 13.
	cmd := exec.CommandContext(context.Background(), "/usr/sbin/scutil")
	cmd.Stdin = strings.NewReader("show State:/Network/Global/Proxies\n")
	out, err := cmd.Output()
	if err != nil {
		logrus.WithError(err).Debug("Failed to run scutil, falling back to system_profiler")
		return proxySettingsFromSystemProfiler()
	}
	return proxySettingsFromSCUtil(string(out)), nil
})

// proxySettingsFromSCUtil parses the dictionary printed by scutil. The nested dictionaries, such as
// the per-interface settings in __SCOPED__, are ignored. Example:
//
//	<dictionary> {
//	  ExceptionsList : <array> {
//	    0 : *.local
//	  }
//	  HTTPEnable : 1
//	  HTTPPort : 8080
//	  HTTPProxy : proxy.example.com
//	  __SCOPED__ : <dictionary> {
//	    en0 : <dictionary> {
//	      HTTPEnable : 1
//	    }
//	  }
//	}
//
// The output is "No such key" when no network is up.
func proxySettingsFromSCUtil(out string) map[string]string {
	values := make(map[string]string)
	depth := 0
	for line := range strings.SplitSeq(out, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case line == "}":
			depth--
		case strings.HasSuffix(line, "{"):
			depth++
		case depth == 1:
			if k, v, ok := strings.Cut(line, " : "); ok {
				values[k] = v
			}
		}
	}
	env := make(map[string]string)
	for name, prefix := range map[string]string{"ftp_proxy": "FTP", "http_proxy": "HTTP", "https_proxy": "HTTPS"} {
		// See the comment in proxySettingsFromSystemProfiler about the proxies with a username.
		if values[prefix+"Enable"] == "1" && values[prefix+"User"] == "" && values[prefix+"Proxy"] != "" {
			port := values[prefix+"Port"]
			if port == "0" { // unset
				port = ""
			}
			env[name] = proxyURL(values[prefix+"Proxy"], port)
		}
	}
	return env
}

func proxySettingsFromSystemProfiler() (map[string]string, error) {
	nwData, err := sysprof.NetworkData()
	if err != nil {
		return nil, err
	}
	env := make(map[string]string)
	if len(nwData) > 0 {
		// Return proxy settings from the first interface that has an IPv4 address.
		// The networks are in service order already.
		var proxies sysprof.Proxies
		for _, nw := range nwData {
			if len(nw.IPv4.Addresses) > 0 {
				proxies = nw.Proxies
				break
			}
		}
		// Proxies with a username are not going to work because the password is stored in a keychain.
		// If users are fine with exposing the username/password, they can set the proxy to
		// "http://username:password@proxyhost.com" in the system settings (or in lima.yaml).
		if proxies.FTPEnable == "yes" && proxies.FTPUser == "" {
			env["ftp_proxy"] = proxyURL(proxies.FTPProxy, proxies.FTPPort)
		}
		if proxies.HTTPEnable == "yes" && proxies.HTTPUser == "" {
			env["http_proxy"] = proxyURL(proxies.HTTPProxy, proxies.HTTPPort)
		}
		if proxies.HTTPSEnable == "yes" && proxies.HTTPSUser == "" {
			env["https_proxy"] = proxyURL(proxies.HTTPSProxy, proxies.HTTPSPort)
		}
		// Not setting up "no_proxy" variable; the values from the proxies.ExceptionList are
		// not understood by most applications checking "no_proxy". The default value would
		// be "*.local,169.254/16". Users can always specify env.no_proxy in lima.yaml.
	}
	return env, nil
}
