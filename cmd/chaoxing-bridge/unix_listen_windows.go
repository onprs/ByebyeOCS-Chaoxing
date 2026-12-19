//go:build windows

package main

import "net"

func listenUnixWithPermissions(sockPath string) (net.Listener, error) {
	return net.Listen("unix", sockPath)
}
