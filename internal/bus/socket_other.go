//go:build windows

package bus

import (
	"fmt"
	"net"
)

func listenUnix(sockPath string) (net.Listener, error) {
	return nil, fmt.Errorf("unix domain sockets are not supported on windows (requested %s)", sockPath)
}
