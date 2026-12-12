//go:build windows

package tun

import (
	"context"
	"core/logger"
	"errors"
	"fmt"
	"net"
	"os/exec"
	"strings"
	"sync"
	"time"

	wgtun "golang.zx2c4.com/wireguard/tun"
)

type winTunDevice struct {
	dev       wgtun.Device
	name      string
	routePlan []winRoute
	routeMu   sync.Mutex
	closeOnce sync.Once
	closeErr  error
}

func (d *winTunDevice) Read(p []byte) (int, error) {
	bufs := [][]byte{p}
	sizes := make([]int, 1)
	_, err := d.dev.Read(bufs, sizes, 0)
	if err != nil {
		return 0, err
	}
	return sizes[0], nil
}

func (d *winTunDevice) Write(p []byte) (int, error) {
	bufs := [][]byte{p}
	_, err := d.dev.Write(bufs, 0)
	if err != nil {
		return 0, err
	}
	return len(p), nil
}

func (d *winTunDevice) Close() error {
	d.closeOnce.Do(func() {
		d.routeMu.Lock()
		removeRoutes(d.routePlan)
		d.routeMu.Unlock()
		d.closeErr = d.dev.Close()
	})
	return d.closeErr
}

func (d *winTunDevice) Name() string { return d.name }

// OpenTun Windows 版本 (基于 wireguard-go)
func OpenTun(ctx context.Context, name string, virtualIP string, cidr string) (Device, error) {
	return openTun(ctx, name, virtualIP, cidr, nil)
}

// OpenTunWithDefaultRoute creates a Windows TUN device whose IPv4 traffic is
// captured by two split default routes. bypass contains the currently active
// Gullix QUIC/relay endpoint addresses. They receive host routes through the
// physical default gateway before the split routes are installed, so the
// control connection does not get routed back into the TUN.
func OpenTunWithDefaultRoute(ctx context.Context, name string, virtualIP string, cidr string, bypass []net.IP) (Device, error) {
	if len(bypass) == 0 {
		return nil, errors.New("启用 Windows 全流量 TUN 时必须提供 Gullix 控制端点绕行地址")
	}
	return openTun(ctx, name, virtualIP, cidr, bypass)
}

// EnableFullRoute extends an already-created Windows TUN device with split
// default routes. OpenPeer can therefore establish the virtual link first,
// then the exit coordinator can add the endpoint bypass routes once it knows
// which QUIC or relay addresses must remain on the physical network.
func EnableFullRoute(device Device, bypass []net.IP) error {
	tunDev, ok := device.(*winTunDevice)
	if !ok {
		return errors.New("设备不是 Windows TUN")
	}
	if len(uniqueIPv4(bypass)) == 0 {
		return errors.New("没有可用的 IPv4 控制端点绕行地址")
	}

	tunDev.routeMu.Lock()
	defer tunDev.routeMu.Unlock()
	for _, route := range tunDev.routePlan {
		if route.destination == "0.0.0.0/1" || route.destination == "128.0.0.0/1" {
			return nil
		}
	}

	routes, err := addFullRoutes(tunDev.name, bypass)
	if err != nil {
		return err
	}
	tunDev.routePlan = append(tunDev.routePlan, routes...)
	return nil
}

// EnableExitRoute is the stable platform hook used by the exit-mode
// coordinator. It keeps the route policy name separate from the generic
// full-route helper while sharing the same rollback and cleanup state.
func EnableExitRoute(device Device, bypass []net.IP) error {
	return EnableFullRoute(device, bypass)
}

func openTun(ctx context.Context, name string, virtualIP string, cidr string, bypass []net.IP) (Device, error) {
	// 1. 创建 TUN 设备
	// wireguard-go 的 CreateTUN 在 Windows 上会使用 Wintun 驱动
	dev, err := wgtun.CreateTUN(name, 1400)
	if err != nil {
		return nil, fmt.Errorf("创建 TUN 设备失败: %w", err)
	}

	// 2. 获取系统分配的实际接口名
	// 这一点很重要，因为 Windows 可能会对名称做处理
	realName, err := dev.Name()
	if err != nil {
		dev.Close()
		return nil, fmt.Errorf("获取 TUN 设备名称失败: %w", err)
	}

	// 3. 配置 IP 地址和掩码
	mask, err := maskFromCIDR(cidr)
	if err != nil {
		dev.Close()
		return nil, fmt.Errorf("解析 CIDR 失败: %w", err)
	}

	cmd := exec.Command("netsh", "interface", "ipv4", "set", "address",
		"name="+realName, "source=static", "addr="+virtualIP, "mask="+mask, "gateway=none")
	if out, err := cmd.CombinedOutput(); err != nil {
		dev.Close()
		return nil, fmt.Errorf("配置 IP 失败: %w, 输出: %s", err, string(out))
	}

	// 4. 等待接口就绪 (使用 net.Interfaces 更可靠)
	if err := waitForInterface(realName, 5*time.Second); err != nil {
		dev.Close()
		return nil, fmt.Errorf("等待网卡就绪超时: %w", err)
	}

	// 5. 添加路由
	routePlan, err := addRoutes(cidr, realName, bypass)
	if err != nil {
		dev.Close()
		return nil, err
	}

	// 6. 组装 Device 对象
	tunDev := &winTunDevice{
		dev:       dev,
		name:      realName,
		routePlan: routePlan,
	}

	// 7. 优雅关闭
	go func() {
		<-ctx.Done()
		logger.Sugar.Infof("正在关闭并销毁 TUN 设备 [%s]...", realName)
		_ = tunDev.Close()
	}()

	return tunDev, nil
}

// waitForInterface 轮询检查网卡是否已就绪 (使用 net.Interfaces 更可靠)
func waitForInterface(name string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		ifaces, err := net.Interfaces()
		if err == nil {
			for _, i := range ifaces {
				if i.Name == name {
					return nil
				}
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	return fmt.Errorf("等待网卡 %s 就绪超时", name)
}

type winRoute struct {
	destination string
	mask        string
	interfaceID string
	gateway     string
}

func addRoutes(cidr, ifName string, bypass []net.IP) ([]winRoute, error) {
	if cidr == "" || ifName == "" {
		return nil, fmt.Errorf("cidr 和设备名不能为空")
	}

	plan := []winRoute{{destination: cidr, interfaceID: ifName}}
	if err := addRoute(cidr, ifName); err != nil {
		return nil, err
	}

	if len(bypass) == 0 {
		return plan, nil
	}

	routes, err := addFullRoutes(ifName, bypass)
	if err != nil {
		removeRoutes(plan)
		return nil, err
	}
	return append(plan, routes...), nil
}

func addFullRoutes(ifName string, bypass []net.IP) ([]winRoute, error) {
	addresses := uniqueIPv4(bypass)
	if len(addresses) == 0 {
		return nil, errors.New("没有可用的 IPv4 控制端点绕行地址")
	}

	gateway, err := defaultGateway()
	if err != nil {
		return nil, fmt.Errorf("读取 Windows 物理默认网关失败: %w", err)
	}

	plan := make([]winRoute, 0, len(addresses)+2)
	for _, ip := range addresses {
		route := winRoute{
			destination: ip.String(),
			mask:        "255.255.255.255",
			gateway:     gateway.String(),
		}
		if err := addHostRoute(route); err != nil {
			removeRoutes(plan)
			return nil, fmt.Errorf("为 Gullix 控制端点 %s 添加绕行路由失败: %w", ip, err)
		}
		plan = append(plan, route)
	}

	for _, cidr := range []string{"0.0.0.0/1", "128.0.0.0/1"} {
		route := winRoute{destination: cidr, interfaceID: ifName}
		if err := addRoute(cidr, ifName); err != nil {
			removeRoutes(plan)
			return nil, fmt.Errorf("添加 Windows 全流量路由 %s 失败: %w", cidr, err)
		}
		plan = append(plan, route)
	}
	return plan, nil
}

func addRoute(cidr, ifName string) error {
	if cidr == "" || ifName == "" {
		return fmt.Errorf("cidr 和设备名不能为空")
	}
	cmd := exec.Command("netsh", "interface", "ipv4", "add", "route",
		cidr, ifName, "0.0.0.0", "metric=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("添加路由失败: %w, 输出: %s", err, string(out))
	}
	return nil
}

func addHostRoute(route winRoute) error {
	if route.destination == "" || route.mask == "" || route.gateway == "" {
		return errors.New("绕行路由参数不完整")
	}
	cmd := exec.Command("route", "ADD", route.destination, "MASK", route.mask, route.gateway, "METRIC", "1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("route ADD 失败: %w, 输出: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func removeRoutes(routes []winRoute) {
	for index := len(routes) - 1; index >= 0; index-- {
		route := routes[index]
		if route.mask != "" {
			exec.Command("route", "DELETE", route.destination, "MASK", route.mask, route.gateway).Run()
			continue
		}
		removeRoute(route.destination, route.interfaceID)
	}
}

func removeRoute(cidr, ifName string) {
	if cidr == "" || ifName == "" {
		return
	}
	exec.Command("netsh", "interface", "ipv4", "delete", "route", cidr, ifName).Run()
}

func defaultGateway() (net.IP, error) {
	out, err := exec.Command("route", "PRINT", "-4", "0.0.0.0").CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("route PRINT 失败: %w, 输出: %s", err, strings.TrimSpace(string(out)))
	}
	return parseDefaultGateway(out)
}

func parseDefaultGateway(output []byte) (net.IP, error) {
	for _, line := range strings.Split(string(output), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 4 || fields[0] != "0.0.0.0" || fields[1] != "0.0.0.0" {
			continue
		}
		gateway := net.ParseIP(fields[2]).To4()
		if gateway != nil && !gateway.IsUnspecified() {
			return gateway, nil
		}
	}
	return nil, errors.New("未找到 IPv4 默认网关")
}

func uniqueIPv4(addresses []net.IP) []net.IP {
	seen := make(map[string]struct{}, len(addresses))
	result := make([]net.IP, 0, len(addresses))
	for _, address := range addresses {
		ipv4 := address.To4()
		if ipv4 == nil || ipv4.IsUnspecified() {
			continue
		}
		key := ipv4.String()
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		result = append(result, ipv4)
	}
	return result
}

func maskFromCIDR(cidr string) (string, error) {
	_, ipNet, err := net.ParseCIDR(cidr)
	if err != nil {
		return "", err
	}
	mask := ipNet.Mask
	if len(mask) != 4 {
		return "", fmt.Errorf("只支持 IPv4")
	}
	return fmt.Sprintf("%d.%d.%d.%d", mask[0], mask[1], mask[2], mask[3]), nil
}
