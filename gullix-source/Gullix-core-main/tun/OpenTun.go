//go:build !windows && !linux && !darwin

package tun

import (
	"context"
	"fmt"
	"net"
)

func OpenTun(ctx context.Context, name string, virtualIP string, cidr string) (Device, error) {
	//todo:多系统适配
	return nil, fmt.Errorf("当前 系统 节点尚未适配 TUN 虚拟网卡模式，请走普通端口转发")
}

func OpenExitPeer(context.Context, string, string, string, string) (Device, error) {
	return nil, fmt.Errorf("当前平台不提供 Android 出口设备")
}

func EnableExitRoute(Device, []net.IP) error {
	return fmt.Errorf("当前平台不提供 Windows 全流量路由")
}
