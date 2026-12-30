// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package usernet

import (
	"io"
	"strings"

	"github.com/sirupsen/logrus"
)

// sshDialErrorFilter is an output of the standard logger that demotes the errors on dialing
// the SSH port of the guest to the debug level.
//
// gvisor-tap-vsock forwards the SSH port with tcpproxy, which prints the errors to the standard logger.
// The errors are expected until the guest finishes booting or rebooting, as the host agent retries SSH.
type sshDialErrorFilter struct {
	io.Writer
}

func (f *sshDialErrorFilter) Write(p []byte) (int, error) {
	// e.g., `2006/01/02 15:04:05 tcpproxy: for incoming conn 127.0.0.1:57211, error dialing "192.168.5.15:22": ...`
	_, msg, ok := strings.Cut(string(p), "tcpproxy: for incoming conn ")
	if ok && strings.Contains(msg, `:22": `) {
		logrus.Debugf("tcpproxy: for incoming conn %s", strings.TrimSpace(msg))
		return len(p), nil
	}
	return f.Writer.Write(p)
}
