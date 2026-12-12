//go:build !android && !darwin

package tun

import (
	"context"
	"errors"
	"net"
)

const HostAliases = true

func StartPlatform(context.Context) error { return nil }
func Ready() bool                         { return true }

func CheckPermission(context.Context) error {
	if !IsAdmin() {
		return errors.New("开启 TUN 组网需要管理员权限。请先停止核心，退出并以管理员身份运行 Gullix，然后启动核心并开启此开关")
	}
	return nil
}

func OpenPeer(ctx context.Context, name, localIP, _ string, cidr string) (Device, error) {
	return OpenTun(ctx, name, localIP, cidr)
}

// OpenExitPeer is only implemented by Android. Desktop peers use a normal
// TUN device and install their platform-specific full-route policy separately.
func OpenExitPeer(context.Context, string, string, string, string) (Device, error) {
	return nil, errors.New("当前平台不提供 Android 出口设备")
}

func EnableExitRoute(Device, []net.IP) error {
	return errors.New("当前平台不提供 Windows 全流量路由")
}
