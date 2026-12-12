//go:build linux && !android

package tun

import (
	"errors"
	"net"
)

func EnableExitRoute(Device, []net.IP) error {
	return errors.New("当前平台不提供 Windows 全流量路由")
}
