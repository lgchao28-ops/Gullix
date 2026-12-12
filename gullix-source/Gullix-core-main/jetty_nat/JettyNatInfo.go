/*
   Copyright (C) 2026  X140J

   This program is free software: you can redistribute it and/or modify
   it under the terms of the GNU Affero General Public License as published by
   the Free Software Foundation, either version 3 of the License, or
   (at your option) any later version.

   This program is distributed in the hope that it will be useful,
   but WITHOUT ANY WARRANTY; without even the implied warranty of
   MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
   GNU Affero General Public License for more details.

   You should have received a copy of the GNU Affero General Public License
   along with this program.  If not, see <https://www.gnu.org/licenses/>.
*/

package JettyNat

import (
	"context"
	"core/core_grpc"
	"core/jetty_grpc"
	"core/logger"
	"core/tun"
	"core/tun/tunnel"
	"encoding/json"
	"errors"
	"fmt"

	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/quic-go/quic-go"
)

type Info struct {
	preferIPv6      bool
	relayForwards   map[string]*relayForward
	forwardSetupMu  sync.Mutex
	forwardWorkers  sync.WaitGroup
	stoppedForwards map[string]time.Time
	isRelay         bool
	relayPubKey     string
	relayBandwidth  *relayBandwidthLimiter
	authorized      chan struct{}
	lastRTT         time.Duration
	tunSetupMu      sync.Mutex
	lastTunAttempt  time.Time
	Status          string
	Mod             int
	Name            string
	PublicKey       string

	master *Info

	quic QuicConnection
	Addr net.Addr

	tun         *Tun
	grpcClient  jetty_grpc.ControlServiceClient
	connectTime time.Time
	activeTime  time.Duration
	Forwards    map[string]*Forward

	ctx    context.Context
	cancel context.CancelFunc

	mu              sync.Mutex
	reconnectMu     sync.Mutex
	discoveryWindow time.Time
	discoveryCount  int
	discoveryHealth discoveryHealth
}

type ForwardInfo struct {
	LAddr string `json:"LAddr"`
	RAddr string `json:"RAddr"`
	Proto string `json:"Proto"`
}

type QuicConnection struct {
	Conn          *quic.Conn
	ControlStream *quic.Stream
	DataStream    map[uint64]*quic.Stream
	WaitStream    map[uint64]chan *quic.Stream
	DataStreamID  atomic.Uint64
	Cancel        context.CancelCauseFunc
}

type Tun struct {
	tunAddr string
	dev     *tun.Device
	stream  *quic.Stream
	ctx     context.Context
	cancel  context.CancelFunc
}

const (
	JettyConnectType        = "JettyConnect"
	JettyConnectRequestType = "JettyConnectRequest"
	ForwardName             = "ForwardName"
)

// InfoDTO 是专门用于 JSON 传输和 UI 绑定的“脱水版”结构体
// 它只包含基础数据类型 (string, int 等)，极其安全
type InfoDTO struct {
	Name        string `json:"name"`
	Status      string `json:"status"`
	MasterName  string `json:"masterName"`  // 剥离指针，只传名称，防止死循环
	Addr        string `json:"addr"`        // 接口转字符串
	TunAddr     string `json:"tunAddr"`     // IP 转字符串
	ConnectTime string `json:"connectTime"` // 格式化为人类可读的时间
	ActiveTime  string `json:"activeTime"`  // 转换为字符串 (如 "2h15m")
	ForwardNum  int    `json:"forwardNum"`  // 不传整个 map，只传有几个转发任务，防止数据过于臃肿
}

// ToDTO 将底层的 Info 实体安全地转换为可传输的 DTO 对象
func (info *Info) ToDTO() *core_grpc.InfoDTO {
	info.mu.Lock()
	defer info.mu.Unlock()

	// 1. 安全提取 Master 名称
	masterName := "None"
	if info.master != nil {
		masterName = info.master.Name
	}

	// 2. 安全提取并转换地址
	addrStr := "Unknown"
	if info.Addr != nil {
		addrStr = info.Addr.String()
	}

	tunAddrStr := ""
	if info.tun != nil && info.tun.ctx.Err() == nil {
		tunAddrStr = info.tun.tunAddr
	}

	// 3. 返回纯净的结构体
	return &core_grpc.InfoDTO{
		Name:           info.Name,
		PublicKey:      info.PublicKey,
		RelayPublicKey: info.relayPubKey,
		Delay:          formatRTT(info.lastRTT),
		Status:         info.Status,
		MasterName:     masterName,
		Addr:           addrStr,
		TunAddr:        tunAddrStr,
		ConnectTime:    info.connectTime.Format("2006-01-02 15:04:05"),
		ActiveTime:     info.activeTime.String(),
		ForwardNum:     int32(len(info.Forwards)),
	}
}

// ForwardDTO 是专门用于跨端传输的转发规则结构体
type ForwardDTO struct {
	Name       string `json:"name"`
	Notice     string `json:"notice"`
	Master     bool   `json:"master"`
	TargetName string `json:"targetName"`
	LAddr      string `json:"lAddr"` // 本地监听地址
	RAddr      string `json:"rAddr"` // 远程目标地址
	Proto      string `json:"proto"` // 协议类型 (tcp/udp)
}

// ToDTO 将包含底层网络监听器的 Forward 实体转换为安全的传输对象
func (f *Forward) ToDTO() *core_grpc.ForwardDTO {
	// 防御性提取绑定的节点名称
	targetName := "Unknown"
	targetPublicKey := ""
	if f.Target != nil {
		targetName = f.Target.GetName()
		targetPublicKey = f.Target.GetPubKey()
	}

	return &core_grpc.ForwardDTO{
		Name:            f.Name,
		Master:          f.Master,
		TargetName:      targetName,
		TargetPublicKey: targetPublicKey,
		LAddr:           f.Info.LAddr,
		RAddr:           f.Info.RAddr,
		Proto:           f.Info.Proto,
	}
}

func (info *Info) GetName() string {
	info.mu.Lock()
	defer info.mu.Unlock()
	return info.Name
}

func (info *Info) acceptInfo(ch chan error) (err error) {
	defer func() {
		ch <- err
		close(ch)
	}()

	ctx, cancel := context.WithTimeout(info.ctx, 5*time.Second)
	defer cancel()
	req, err := info.grpcClient.GetPeerInfo(ctx, nil)
	if err != nil {
		return err
	} else if req.Success {
		info.mu.Lock()
		info.Name = req.Name
		info.PublicKey = req.PublicKey
		info.preferIPv6 = req.PreferIPv6
		info.mu.Unlock()
	}
	M, ok := NatInfoMgr.GetByName(req.MasterName)
	if ok {
		info.mu.Lock()
		info.master = M
		info.mu.Unlock()
	}

	return nil
}

// TotalTraffic reports counters for the current QUIC session.
func (info *Info) TotalTraffic() (sent, received uint64, loss float64) {
	if info.quic.Conn == nil {
		return 0, 0, 0
	}
	stats := info.quic.Conn.ConnectionStats()
	if stats.PacketsSent > 0 {
		loss = float64(min(stats.PacketsLost, stats.PacketsSent)) / float64(stats.PacketsSent)
	}
	return stats.BytesSent, stats.BytesReceived, loss
}

func (info *Info) GetConnectActiveTime() time.Duration {
	info.mu.Lock()
	defer info.mu.Unlock()
	return info.activeTime
}

func (info *Info) Remove() error {
	_ = info.Close()

	m := GetManager()
	if m == nil {
		return errors.New("get jettyMgr filed")
	}

	m.mu.Lock()
	delete(m.jetty, info.PublicKey)
	m.mu.Unlock()
	return nil
}

func (info *Info) Close() error {
	if info.cancel != nil {
		info.cancel()
	}
	info.StopTun()

	err := info.quic.Conn.CloseWithError(0, "close")
	if err != nil {
		logger.Sugar.Error(err)
		return err
	}
	return nil
}

func (info *Info) watchConn(conn *quic.Conn) {
	ctx := conn.Context()

	// 启动后台心跳协程
	go func() {

		ticker := time.NewTicker(2 * time.Second)
		defer ticker.Stop()

		for {
			select {
			case <-ctx.Done():
				info.SetStatus("Offline")
				return
			case <-ticker.C:
				go info.tryAutoTun()
				start := time.Now()
				reqc := make(chan bool, 1)
				errc := make(chan error, 1)
				go func() {
					ctx, cancel := context.WithTimeout(info.ctx, 2*time.Second)
					defer cancel()
					req, err := info.grpcClient.Test(ctx, nil)
					if err != nil {
						errc <- err
						return
					}
					reqc <- req.Success
				}()

				select {
				case <-reqc:
					info.mu.Lock()
					info.lastRTT = time.Since(start)
					info.mu.Unlock()
					info.SetStatus("Online")
					info.SetActiveTimeSinceConnect()
				case <-errc:
					info.SetStatus("Offline")
					return
				case <-time.After(2 * time.Second):
					info.SetStatus("Unknown")
				case <-ctx.Done():
					info.SetStatus("Offline")
					return
				}
			}
		}
	}()

	<-conn.Context().Done()

	SendNewDisconnectCh(info)

	info.mu.Lock()
	forwardsToStop := info.Forwards
	info.Forwards = make(map[string]*Forward)
	info.mu.Unlock()

	go func() {
		for _, f := range forwardsToStop {
			f.Stop()
		}
	}()

	logger.Sugar.Infof("与 %s 断开连接", info.Name)
}

func (info *Info) SetStatus(s string) {
	info.mu.Lock()
	defer info.mu.Unlock()
	info.Status = s
}

func (info *Info) SetName(name string) {
	info.mu.Lock()
	info.Name = name
	info.mu.Unlock()
}

func (info *Info) GetStatus() string {
	info.mu.Lock()
	defer info.mu.Unlock()
	return info.Status
}

func (info *Info) GetPubKey() string {
	info.mu.Lock()
	defer info.mu.Unlock()
	return info.PublicKey
}

// relayBandwidthForPeer returns one shared limiter for all relay sessions
// carried on this authenticated peer connection.
func (info *Info) relayBandwidthForPeer() *relayBandwidthLimiter {
	info.mu.Lock()
	defer info.mu.Unlock()
	if info.relayBandwidth == nil {
		info.relayBandwidth = newRelayBandwidthLimiter(defaultRelayBytesPerSecond)
	}
	return info.relayBandwidth
}

func (info *Info) GetForward(name string) (*Forward, bool) {
	info.mu.Lock()
	defer info.mu.Unlock()
	f, ok := info.Forwards[name]
	return f, ok
}

func (info *Info) HasForward(name string) bool {
	_, ok := info.GetForward(name)
	return ok
}

// snapshotForwards 并发安全地复制当前所有转发任务，供遍历/排序使用
func (info *Info) snapshotForwards() []*Forward {
	info.mu.Lock()
	defer info.mu.Unlock()
	out := make([]*Forward, 0, len(info.Forwards))
	for _, f := range info.Forwards {
		out = append(out, f)
	}
	return out
}

// GetMaster 并发安全地读取上级节点
func (info *Info) GetMaster() *Info {
	info.mu.Lock()
	defer info.mu.Unlock()
	return info.master
}

// SetMaster 并发安全地设置上级节点
func (info *Info) SetMaster(m *Info) {
	info.mu.Lock()
	info.master = m
	info.mu.Unlock()
}

// SetActiveTimeSinceConnect 记录本次连接已保持的时长（内部加锁读取 connectTime）
func (info *Info) SetActiveTimeSinceConnect() {
	info.mu.Lock()
	info.activeTime = time.Since(info.connectTime)
	info.mu.Unlock()
}

func (info *Info) OpenForward(forward *Forward) error {

	msg := Msg{
		ChID:    0,
		Type:    ForwardTYPE,
		Success: true,
		Message: "forward request",
		Data:    nil,
	}

	forward.Master = true
	payload, _ := json.Marshal(forward)
	msg.Data = payload

	err := info.ControlStreamSendMsg(msg)
	if err != nil {
		return err
	}

	forward.Master = false
	err = info.StartForward(forward)
	if err != nil {
		logger.Sugar.Error(err)
		return err
	}

	return nil
}

func (info *Info) SendOpenForwardName(name string, RAddr string) (bool, error) {
	if !IsValidIPPort(RAddr) {
		return false, fmt.Errorf("地址不合法:%s", RAddr)
	}
	_, ok := info.GetForward(name)
	if ok {
		return false, fmt.Errorf("已有正在转发的同名，同对象服务:%s", name)
	}

	msg := Msg{
		Type:    ForwardName,
		Message: name,
	}
	payload, _ := json.Marshal(RAddr)
	msg.Data = payload

	req, err := info.ControlStreamRequest(msg)
	if err != nil {
		logger.Sugar.Error(err)
		return false, err
	}
	if !req.Success {
		return false, fmt.Errorf("[ERROR] SendOpenForwardName err: %s", req.Message)
	}

	return true, nil

}

func (info *Info) SendOpenForwardByLAddrProto(LAddr string, Proto string, RAddr string) (bool, error) {
	if !IsValidIPPort(RAddr) {
		return false, fmt.Errorf("地址不合法:%s", RAddr)
	}

	name := fmt.Sprintf("%s|%s|%s", info.Name, LAddr, Proto)
	if info.HasForward(name) {
		return false, fmt.Errorf("已有正在转发的同名，同对象服务:%s", name)
	}

	msg := Msg{
		Type:    "ForwardServerByLAddrProto",
		Message: name,
	}
	payload, _ := json.Marshal(RAddr)
	msg.Data = payload

	req, err := info.ControlStreamRequest(msg)
	if err != nil {
		logger.Sugar.Error(err)
		return false, err
	}
	if !req.Success {
		return false, fmt.Errorf("[ERROR] SendOpenForwardName err: %s", req.Message)
	}

	return true, nil
}

func (info *Info) Reconnect() error {
	info.reconnectMu.Lock()
	defer info.reconnectMu.Unlock()

	info.mu.Lock()
	currentStatus := info.Status
	info.mu.Unlock()
	if currentStatus == "Online" {
		return nil
	}

	if info.master != nil {
		info.master.mu.Lock()
		masterStatus := info.master.Status
		info.master.mu.Unlock()

		if masterStatus == "Offline" {
			err := info.master.Reconnect()
			if err != nil {
				return err
			}
		}

		err := info.master.JettyConnect(info.Name)
		if err != nil {
			return err
		}
	} else {
		err := NatInfoMgr.DirectConnect(info.Addr)
		if err != nil {
			return err
		}
	}
	return nil
}

// StartTunMode 和用户开启一个网段的组网。
func (info *Info) StartTunMode() error {
	return info.startTunMode(false)
}

// StartExitMode requests an IPv4 exit session on an Android peer.
func (info *Info) StartExitMode() error {
	return info.startTunMode(true)
}

func (info *Info) startTunMode(exit bool) error {
	info.tunSetupMu.Lock()
	defer info.tunSetupMu.Unlock()
	info.mu.Lock()
	active := info.tun != nil && info.tun.ctx.Err() == nil
	info.mu.Unlock()
	if active {
		return nil
	}
	_, cancelProbe, err := info.withTunProbe()
	if err != nil {
		return err
	}
	cancelProbe()
	ctx := info.ctx

	PeerName := info.tunHostName()

	NatInfoMgr.tunMu.Lock()
	defer NatInfoMgr.tunMu.Unlock()
	if !NatInfoMgr.Config.tunReady() {
		return errors.New("本机已关闭 TUN 组网")
	}

	stream, u, err := info.OpenDataStream()
	if err != nil {
		return err
	}

	ctx2, cancel := context.WithCancel(ctx)
	committed := false
	defer func() {
		if !committed {
			cancel()
			stream.CancelRead(0)
			stream.CancelWrite(0)
		}
	}()

	setupCtx, setupCancel := context.WithTimeout(ctx2, 15*time.Second)
	defer setupCancel()
	request := &jetty_grpc.DateStreamRespown{Id: u}
	if exit {
		request.OccupiedCIDRs = append(request.OccupiedCIDRs, exitTunMarker)
	}
	for _, network := range NatInfoMgr.GetOccupiedIP() {
		request.OccupiedCIDRs = append(request.OccupiedCIDRs, network.String())
	}
	ipResp, err := info.grpcClient.StartTunMode(setupCtx, request)
	if err != nil {
		cancel()
		return err
	}

	clientIP, hostIP := ipResp.VirtualIP, ipResp.Gateway
	_, ipNet, err := net.ParseCIDR(ipResp.CIDR)
	if err != nil {
		return err
	}
	if overlapsAnyNetwork(ipNet, NatInfoMgr.GetOccupiedIP()) {
		return fmt.Errorf("对方分配的虚拟网段 %s 已被占用", ipNet)
	}
	var dev tun.Device
	dev, err = tun.OpenPeer(ctx2, PeerName, clientIP, hostIP, ipResp.CIDR)
	if err != nil {
		return fmt.Errorf("创建 TUN 失败: %w", err)
	}
	if exit {
		if err := tun.EnableExitRoute(dev, info.exitBypassIPs()); err != nil {
			_ = dev.Close()
			return fmt.Errorf("应用 Windows 全流量路由失败: %w", err)
		}
	}
	if err := registerTunHost(hostIP, PeerName); err != nil {
		_ = dev.Close()
		return err
	}
	logger.Sugar.Infof("已在 %s 开启 tun", clientIP)

	go func() {
		if err := tunnel.Pipe(ctx2, dev, stream); err != nil {
			logger.Sugar.Warnf("tunnel copy err: %s", err)
		}
		cancel()
	}()
	go func() {
		<-ctx2.Done()
		_ = dev.Close()
		_ = tun.RemoveHost(PeerName)
		SendNewCoreMsgCh(CoreMsg{Level: 1, Msg: fmt.Sprintf("已与 %s 断开组网", PeerName)})
	}()

	NatInfoMgr.AddOccupiedIP(ctx2, ipNet)
	committed = true
	info.SetTun(Tun{
		tunAddr: hostIP,
		dev:     &dev,
		stream:  stream,
		ctx:     ctx2,
		cancel:  cancel,
	})
	if exit {
		SendNewCoreMsgCh(CoreMsg{Level: 0, Msg: fmt.Sprintf("已与 %s 开启 Android IPv4 出口，Windows 全流量路由已应用", PeerName)})
	}

	return nil
}

func (info *Info) exitBypassIPs() []net.IP {
	var addresses []net.IP
	info.mu.Lock()
	conn := info.quic.Conn
	peerAddr := info.Addr
	info.mu.Unlock()
	if conn != nil {
		peerAddr = conn.RemoteAddr()
	}
	if udp, ok := peerAddr.(*net.UDPAddr); ok {
		if ip := udp.IP.To4(); ip != nil {
			addresses = append(addresses, ip)
		}
	}
	if peerAddr != nil {
		host, _, err := net.SplitHostPort(peerAddr.String())
		if err == nil {
			if ip := net.ParseIP(host).To4(); ip != nil {
				addresses = append(addresses, ip)
			}
		}
	}
	return addresses
}

func (info *Info) SetTun(tun2 Tun) {
	info.mu.Lock()
	defer info.mu.Unlock()
	info.tun = &tun2
}

func (t *Tun) Close() {
	t.cancel()
	if t.stream != nil {
		t.stream.CancelRead(0)
		t.stream.CancelWrite(0)
		_ = t.stream.Close()
	}
}
