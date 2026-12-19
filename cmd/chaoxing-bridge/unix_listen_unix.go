//go:build !windows

package main

import (
	"fmt"
	"net"
	"os"
	"sync"
	"syscall"
)

var unixListenMu sync.Mutex

func listenUnixWithPermissions(sockPath string) (net.Listener, error) {
	unixListenMu.Lock()
	oldMask := syscall.Umask(0o177)
	listener, err := net.Listen("unix", sockPath)
	syscall.Umask(oldMask)
	unixListenMu.Unlock()
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(sockPath, 0o600); err != nil {
		_ = listener.Close()
		_ = os.Remove(sockPath)
		return nil, fmt.Errorf("设置 Unix Socket 权限失败: %w", err)
	}
	return listener, nil
}
