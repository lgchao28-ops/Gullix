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
	"core/tun"
	"core/tun/tunnel"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"sync"
	"time"

	"core/auth"
	"core/jetty_grpc"
	"core/logger"
	"core/relaypolicy"
)

type jettyControlServer struct {
	info *Info
	jetty_grpc.UnimplementedControlServiceServer
}

func (j *jettyControlServer) SendCommand(c context.Context, r *jetty_grpc.ControlMsg) (*jetty_grpc.ControlMsg, error) {
	msg := MsgHandler(j.info, Msg{
		Type:     r.Type,
		Success:  r.Success,
		Message:  r.Message,
		Data:     r.Data,
		StreamID: r.StreamID,
	})

	return &jetty_grpc.ControlMsg{Type: msg.Type, Success: msg.Success, Message: msg.Message, Data: msg.Data, StreamID: msg.StreamID}, nil
}

func (j *jettyControlServer) Test(context.Context, *jetty_grpc.BaseRespown) (*jetty_grpc.BaseRespown, error) {
	return &jetty_grpc.BaseRespown{Success: true}, nil
}

func (j *jettyControlServer) GetPeerInfo(context.Context, *jetty_grpc.Null) (*jetty_grpc.GetPeerInfoRespown, error) {
	masterName := ""
	j.info.mu.Lock()
	defer j.info.mu.Unlock()
	if j.info.master != nil {
		masterName = j.info.master.Name
	}
	return &jetty_grpc.GetPeerInfoRespown{
		Success:    true,
		Name:       NatInfoMgr.Config.Common.Name,
		MasterName: masterName,
		PreferIPv6: NatInfoMgr.Config.PreferIPv6(),
		PublicKey:  NatInfoMgr.Config.Key.PublicKey,
	}, nil
}

func (j *jettyControlServer) AuthChallenge(c context.Context, r *jetty_grpc.AuthChallengeRequest) (*jetty_grpc.AuthChallengeRespown, error) {
	challengeBytes, err := hex.DecodeString(r.Code)
	if err != nil {
		return &jetty_grpc.AuthChallengeRespown{Success: false}, errors.New("非法的挑战码格式")
	}

	cfg := NatInfoMgr.GetConfig()
	myPrivateKey := cfg.Key.PrivateKey

	signature, err := auth.SignChallenge(myPrivateKey, challengeBytes)
	if err != nil {
		return &jetty_grpc.AuthChallengeRespown{Success: false}, errors.New("内部签名计算失败")
	}

	return &jetty_grpc.AuthChallengeRespown{Success: true, RemoteSig: signature}, nil
}

func (j *jettyControlServer) AwaitPeerApproval(ctx context.Context, _ *jetty_grpc.Null) (*jetty_grpc.BaseRespown, error) {
	select {
	case <-j.info.authorized:
		return &jetty_grpc.BaseRespown{Success: true}, nil
	case <-j.info.ctx.Done():
		return nil, j.info.ctx.Err()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (j *jettyControlServer) ToJettyConnect(c context.Context, r *jetty_grpc.ToJettyConnectRequest) (*jetty_grpc.ToJettyConnectRespown, error) {
	if j.discoveryOnly() {
		return nil, errors.New("灯塔不提供名称寻址")
	}
	info, ok := NatInfoMgr.GetByName(r.TargetName)
	if !ok {
		return &jetty_grpc.ToJettyConnectRespown{Success: false}, errors.New("未找到对象")
	}
	targetinfo := info.ToDTO()
	ctmInfo := j.info.ToDTO()
	timeNow := time.Now().String()
	_, err := info.grpcClient.JettyConnectIncoming(context.Background(), &jetty_grpc.JettyConnectIncomingRequest{
		TargetName: ctmInfo.Name,
		Addr:       ctmInfo.Addr,
		Time:       timeNow,
	})
	if err != nil {
		return &jetty_grpc.ToJettyConnectRespown{Success: false}, errors.New("对方已拒绝连接")
	}

	return &jetty_grpc.ToJettyConnectRespown{Success: true, Addr: targetinfo.Addr, Time: timeNow}, nil
}

func (j *jettyControlServer) JettyConnectIncoming(c context.Context, r *jetty_grpc.JettyConnectIncomingRequest) (*jetty_grpc.JettyConnectIncomingRespown, error) {
	if NatInfoMgr.Config.Lighthouse.Serve || r == nil {
		return nil, errors.New("灯塔不接收入站打洞通知或请求无效")
	}
	if j.discoveryOnly() && !NatInfoMgr.Config.Lighthouse.Serve {
		cfg := NatInfoMgr.Config
		if !j.isRegistered() || !isAutoConnPubKey(r.TargetName) || r.TargetName == cfg.Key.PublicKey || cfg.PeerBlocked(r.TargetName) {
			return nil, errors.New("灯塔报告的连接请求无效或已被屏蔽")
		}
		endpoint, ok := discoveryEndpoint(r.Addr)
		if !ok || (cfg.isCommunityLighthouse(j.info.GetPubKey()) && !relaypolicy.PublicEndpoint(endpoint.Addr())) || !j.info.allowDiscovery() {
			return nil, errors.New("灯塔报告的连接端点无效或请求过于频繁")
		}
		// An authenticated lighthouse may arrange a UDP punch for an unknown
		// peer. Only the signed QUIC handshake can request user approval.
	}
	logger.Sugar.Infof("收到连接信息: %s | Addr: %s", r.TargetName, r.Addr)
	addr, err := net.ResolveUDPAddr("udp", r.Addr)
	if err != nil {
		return &jetty_grpc.JettyConnectIncomingRespown{Success: false}, err
	}

	if j.discoveryOnly() && !NatInfoMgr.Config.Lighthouse.Serve && addr.IP.To4() == nil && !NatInfoMgr.Config.PreferIPv6() {
		return nil, errors.New("IPv6 优先已关闭")
	}

	go sendPackage(addr)
	return &jetty_grpc.JettyConnectIncomingRespown{Success: true}, nil
}

func (j *jettyControlServer) GetForwardServers(context.Context, *jetty_grpc.Null) (*jetty_grpc.GetForwardServersRespown, error) {
	if j.discoveryOnly() {
		return &jetty_grpc.GetForwardServersRespown{}, nil
	}
	fs := NatInfoMgr.GetMyForwardServers()
	var list []*jetty_grpc.ForwardServer
	for _, v := range fs {
		list = append(list, &jetty_grpc.ForwardServer{Name: v.Name, Notice: v.Notice, LAddr: v.LAddr, Proto: v.Proto})
	}

	return &jetty_grpc.GetForwardServersRespown{List: list}, nil
}

func (j *jettyControlServer) GetConnections(context.Context, *jetty_grpc.Null) (*jetty_grpc.GetConnectionsRespown, error) {
	if NatInfoMgr.Config.Lighthouse.Serve {
		if !j.isRegistered() {
			return nil, errors.New("身份认证尚未完成")
		}
		return &jetty_grpc.GetConnectionsRespown{List: []string{j.info.GetPubKey()}}, nil
	}
	if j.discoveryOnly() {
		return &jetty_grpc.GetConnectionsRespown{}, nil
	}
	infoList := NatInfoMgr.GetAllConnectionsOrderByName()

	var list []string
	for _, v := range infoList {
		if v.GetStatus() != "Online" {
			continue
		}
		list = append(list, v.GetName())
	}

	return &jetty_grpc.GetConnectionsRespown{List: list}, nil
}

func (j *jettyControlServer) DoTunMode(ctx context.Context, r *jetty_grpc.BaseRespown) (*jetty_grpc.BaseRespown, error) {
	if r == nil {
		return &jetty_grpc.BaseRespown{Success: false}, nil
	}

	if j.discoveryOnly() || !r.Success || !NatInfoMgr.Config.tunReady() {
		return &jetty_grpc.BaseRespown{Success: false}, nil
	}

	return &jetty_grpc.BaseRespown{Success: true}, nil
}

// StartTunMode todo:自动找到可做的路由，防止路由冲突
func (j *jettyControlServer) StartTunMode(ctx context.Context,
	r *jetty_grpc.DateStreamRespown) (*jetty_grpc.StartTunModeRespown, error) {

	if r == nil || j.discoveryOnly() || !NatInfoMgr.Config.tunReady() {
		return nil, errors.New("未开启TUN模式")
	}

	info := j.info
	supernetCIDR := "10.240.0.0/16"
	poolPrefix := 24

	NatInfoMgr.tunMu.Lock()
	defer NatInfoMgr.tunMu.Unlock()
	if !NatInfoMgr.Config.tunReady() {
		return nil, errors.New("本机已关闭 TUN 组网")
	}

	info.mu.Lock()
	active := info.tun != nil && info.tun.ctx.Err() == nil
	info.mu.Unlock()
	if active {
		return nil, errors.New("此设备已有活跃的 TUN 连接")
	}

	occupied := NatInfoMgr.GetOccupiedIP()
	for _, value := range r.GetOccupiedCIDRs() {
		if len(occupied) >= 512 {
			break
		}
		_, network, err := net.ParseCIDR(value)
		if err == nil {
			prefix, bits := network.Mask.Size()
			if bits == 32 && prefix == poolPrefix && network.IP[0] == 10 && network.IP[1] == 240 {
				occupied = append(occupied, network)
			}
		}
	}
	pool, cidr, gateway, err := FindAvailableIPPool(supernetCIDR, poolPrefix, occupied)
	if err != nil {
		return nil, errors.New("IPPool创建失败")
	}
	clientID := info.tunHostName()

	ip, err := pool.Acquire(clientID)
	if err != nil {
		return nil, err
	}

	stream, err := j.info.GetDataStream(r.Id)
	if err != nil {
		pool.Release(clientID)
		return nil, err
	}

	ctx2, cancel2 := context.WithCancel(info.ctx)
	ipAddr := ip.String()
	var dev tun.Device
	if isExitTunRequest(r.GetOccupiedCIDRs()) {
		dev, err = tun.OpenExitPeer(ctx2, clientID, gateway.String(), ipAddr, cidr)
	} else {
		dev, err = tun.OpenPeer(ctx2, clientID, gateway.String(), ipAddr, cidr)
	}
	if err == nil {
		err = registerTunHost(ipAddr, clientID)
	}
	if err != nil {
		if dev != nil {
			_ = dev.Close()
		}
		pool.Release(clientID)
		cancel2()
		stream.CancelRead(0)
		stream.CancelWrite(0)
		return nil, err
	}

	ctx3, cancel3 := context.WithCancel(ctx2)
	go func() {
		defer cancel2()
		defer cancel3()
		if err := tunnel.Pipe(ctx3, dev, stream); err != nil {
			logger.Sugar.Warnf("tun copy err: %s", err)
		}
	}()
	go func() {
		<-ctx3.Done()
		_ = dev.Close()
		stream.CancelRead(0)
		stream.CancelWrite(0)
		pool.Release(clientID)
		_ = tun.RemoveHost(clientID)
		SendNewCoreMsgCh(CoreMsg{Level: 1, Msg: fmt.Sprintf("已与 %s 断开组网", clientID)})
	}()

	logger.Sugar.Infof("客户端 %s 已分配虚拟 IP: %s", clientID, ip)
	if isExitTunRequest(r.GetOccupiedCIDRs()) {
		SendNewCoreMsgCh(CoreMsg{Level: 0, Msg: fmt.Sprintf("已为 %s 启用 Android IPv4 出口", clientID)})
	}

	NatInfoMgr.AddIPPool(pool)
	NatInfoMgr.AddOccupiedIP(ctx3, pool.subnet)
	info.SetTun(Tun{
		tunAddr: ipAddr,
		dev:     &dev,
		stream:  stream,
		ctx:     ctx2,
		cancel:  cancel2,
	})

	return &jetty_grpc.StartTunModeRespown{
		CIDR:      cidr,
		Gateway:   gateway.String(),
		VirtualIP: ipAddr,
	}, nil
}

type pubKeyProbe struct {
	UUID       []byte
	FormPubkey string
	ToPubKey   string
	Addr       string
	Time       string
}

type pubKeyProbeMgr struct {
	pubKeys map[string]*pubKeyProbe

	probeTTL time.Duration

	mu sync.Mutex
}

var pubKProbe = &pubKeyProbeMgr{
	pubKeys:  make(map[string]*pubKeyProbe),
	probeTTL: 10 * time.Second,
}

// JettyPubConnect todo:加入公钥发包寻找的方法 JettyPubConnect IncomingConnect(已有)
func (j *jettyControlServer) JettyPubConnect(c context.Context, r *jetty_grpc.JettyPubConnectRequest) (*jetty_grpc.JettyPubConnectRespown, error) {
	if NatInfoMgr.Config.Lighthouse.Serve {
		return j.lighthouseDiscover(c, r)
	}
	if j.discoveryOnly() {
		return nil, errors.New("设备不为灯塔传播发现请求")
	}
	logger.Sugar.Infof("收到公钥连接请求:UUID:%s | %s -> %s", r.UUID, r.FormPubkey, r.ToPubKey)
	if r.ToPubKey == "" {
		return nil, errors.New("ToPubKey 为空")
	}
	if r.Addr == "" {
		r.Addr = j.info.Addr.String()
	}

	if pubKProbe.SetIfAbsent(pubKeyProbe{
		UUID:       r.UUID,
		FormPubkey: r.FormPubkey,
		ToPubKey:   r.ToPubKey,
		Addr:       r.Addr,
		Time:       r.Time,
	}) {
		logger.Sugar.Infof("丢去重复请求: %s", r.UUID)
		return nil, errors.New("重复请求")
	}

	if j.info != nil && j.info.PublicKey == r.ToPubKey {
		return &jetty_grpc.JettyPubConnectRespown{Addr: j.info.Addr.String()}, nil
	}

	info, ok := NatInfoMgr.GetByName(r.ToPubKey)
	if ok && info != nil {
		_, err := info.grpcClient.JettyConnectIncoming(context.Background(), &jetty_grpc.JettyConnectIncomingRequest{TargetName: j.info.Name, Addr: r.Addr})
		return &jetty_grpc.JettyPubConnectRespown{Addr: info.Addr.String()}, err
	}

	ctx, cancel := context.WithTimeout(c, pubKProbe.probeTTL)
	defer cancel()
	var Addr chan string
	Addr = make(chan string, 1)
	infos := NatInfoMgr.GetAllConnections()
	go func() {
		var wg sync.WaitGroup
		for _, v := range infos {
			if v == j.info {
				continue
			}
			wg.Go(func() {
				r, err := v.grpcClient.JettyPubConnect(ctx, r)
				if err != nil {
					return
				}
				if r.Addr != "" {
					select {
					case Addr <- r.Addr:
					case <-ctx.Done():
					}
				}
			})
		}
		wg.Wait()
		cancel()
	}()

	select {
	case addr := <-Addr:
		if addr != "" {
			return &jetty_grpc.JettyPubConnectRespown{Addr: addr}, nil
		}
	case <-ctx.Done():
		return nil, errors.New("未找到目标")
	case <-c.Done():
		return nil, errors.New(fmt.Sprintf("已停止"))
	}

	return nil, errors.New(fmt.Sprintf("未找到目标"))
}

// SetIfAbsent 尝试插入, 返回 true 表示 key 已存在(本次未插入)
func (p *pubKeyProbeMgr) SetIfAbsent(r pubKeyProbe) bool {
	if r.UUID == nil {
		return true
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	s := string(r.UUID)
	if _, ok := p.pubKeys[s]; ok {
		return true
	}

	rr := r
	p.pubKeys[s] = &rr

	time.AfterFunc(p.probeTTL, func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		if cur, ok := p.pubKeys[s]; ok && cur == &rr {
			delete(p.pubKeys, s)
		}
	})
	return false
}
