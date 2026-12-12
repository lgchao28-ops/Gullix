package tun

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

const HostAliases = false
const androidVPNTimeout = 5 * time.Second

var androidOverlay = netip.MustParsePrefix("10.240.0.0/16")

// Each peer assigns its own local address. Android selects one source address
// for its VPN, so translate between that address and the negotiated addresses.
var androidLocalIP = netip.MustParseAddr("10.240.255.254")
var androidVPN = &vpnAdapter{peers: make(map[netip.Addr]*vpnPeer)}
var errVPNPermission = errors.New("请在 Gullix 中授权 Android VPN 后开启 TUN 组网")

func AddHost(string, string) error { return nil }
func RemoveHost(string) error      { return nil }

func OpenTun(context.Context, string, string, string) (Device, error) {
	return nil, errors.New("Android TUN 需要已协商的对端虚拟地址")
}

func EnableExitRoute(Device, []net.IP) error {
	return errors.New("Android 设备不作为 Windows 全流量客户端")
}

func StartPlatform(ctx context.Context) error {
	path, err := filepath.Abs("vpn.sock")
	if err != nil {
		return err
	}
	if info, err := os.Lstat(path); err == nil && info.Mode().Type() == os.ModeSocket {
		if err := os.Remove(path); err != nil {
			return err
		}
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return fmt.Errorf("启动 Android VPN 接口: %w", err)
	}
	if err := os.Chmod(path, 0600); err != nil {
		_ = listener.Close()
		return err
	}
	context.AfterFunc(ctx, func() {
		_ = listener.Close()
		androidVPN.mu.Lock()
		defer androidVPN.mu.Unlock()
		remembered := androidVPN.session
		if remembered != nil {
			androidVPN.disconnect(remembered)
		}
	})
	go func() {
		for {
			conn, err := listener.AcceptUnix()
			if err != nil {
				return
			}
			go androidVPN.serve(ctx, conn)
		}
	}()
	return nil
}

func Ready() bool {
	androidVPN.mu.Lock()
	defer androidVPN.mu.Unlock()
	return androidVPN.session != nil
}

func CheckPermission(context.Context) error {
	if !Ready() {
		return errVPNPermission
	}
	return nil
}

type vpnRoutes struct {
	Local   netip.Addr   `json:"local"`
	Remotes []netip.Addr `json:"remotes"`
}

type vpnAdapter struct {
	mu      sync.Mutex
	session *vpnSession
	file    *os.File
	peers   map[netip.Addr]*vpnPeer
}

type vpnSession struct {
	conn    *net.UnixConn
	replies chan vpnReply
	stopped chan struct{}
	once    sync.Once
}

type vpnReply struct {
	file *os.File
	err  error
}

func (s *vpnSession) close() {
	s.once.Do(func() {
		close(s.stopped)
		_ = s.conn.Close()
	})
}

func sameVPNUser(conn *net.UnixConn) bool {
	raw, err := conn.SyscallConn()
	if err != nil {
		return false
	}
	same := false
	err = raw.Control(func(fd uintptr) {
		cred, err := unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
		same = err == nil && int(cred.Uid) == os.Getuid()
	})
	return err == nil && same
}

func (a *vpnAdapter) serve(ctx context.Context, conn *net.UnixConn) {
	defer conn.Close()
	if !sameVPNUser(conn) {
		return
	}
	s := &vpnSession{conn: conn, replies: make(chan vpnReply), stopped: make(chan struct{})}
	a.mu.Lock()
	if ctx.Err() != nil {
		a.mu.Unlock()
		return
	}
	if a.session != nil {
		a.disconnect(a.session)
	}
	a.session = s
	_ = conn.SetWriteDeadline(time.Now().Add(androidVPNTimeout))
	_, err := conn.Write([]byte{'R'})
	a.mu.Unlock()
	defer func() {
		s.close()
		a.mu.Lock()
		a.disconnect(s)
		a.mu.Unlock()
	}()
	if err != nil {
		return
	}
	var status [1]byte
	control := make([]byte, unix.CmsgSpace(4))
	for {
		n, oob, flags, _, err := conn.ReadMsgUnix(status[:], control)
		if err != nil || n == 0 {
			return
		}
		reply := vpnDescriptor(status[0], control[:oob], flags)
		select {
		case s.replies <- reply:
		case <-s.stopped:
			if reply.file != nil {
				_ = reply.file.Close()
			}
			return
		}
	}
}

func vpnDescriptor(status byte, control []byte, flags int) vpnReply {
	var fds []int
	messages, err := unix.ParseSocketControlMessage(control)
	if err == nil {
		for _, message := range messages {
			if rights, err := unix.ParseUnixRights(&message); err == nil {
				fds = append(fds, rights...)
			}
		}
	}
	if status == 'T' && len(fds) == 1 && flags&unix.MSG_CTRUNC == 0 {
		fd := fds[0]
		unix.CloseOnExec(fd)
		// A nonblocking descriptor lets Go interrupt reads when the VPN is replaced.
		if err := unix.SetNonblock(fd, true); err == nil {
			return vpnReply{file: os.NewFile(uintptr(fd), "gullix-vpn")}
		}
	}
	for _, fd := range fds {
		_ = unix.Close(fd)
	}
	if status == 'O' && len(fds) == 0 && flags&unix.MSG_CTRUNC == 0 {
		return vpnReply{}
	}
	return vpnReply{err: errors.New("Android 无法配置虚拟网卡，请检查 VPN 授权和连接状态")}
}

// replaceRoutes serializes Builder.establish requests. Android can have one VPN
// interface for this app, so it installs the complete set of current peer routes.
func (a *vpnAdapter) replaceRoutes() error {
	s := a.session
	if s == nil {
		return errVPNPermission
	}
	routes := vpnRoutes{Local: androidLocalIP, Remotes: make([]netip.Addr, 0, len(a.peers))}
	for remote := range a.peers {
		routes.Remotes = append(routes.Remotes, remote)
	}
	data, err := json.Marshal(routes)
	if err != nil {
		return err
	}
	deadline := time.Now().Add(androidVPNTimeout)
	_ = s.conn.SetWriteDeadline(deadline)
	if _, err := s.conn.Write(append(data, '\n')); err != nil {
		a.disconnect(s)
		return err
	}
	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()
	select {
	case reply := <-s.replies:
		if reply.err != nil {
			return reply.err
		}
		if (reply.file != nil) != (len(routes.Remotes) != 0) {
			if reply.file != nil {
				_ = reply.file.Close()
			}
			a.disconnect(s)
			return errors.New("Android VPN 返回了意外的网卡状态")
		}
		previous := a.file
		a.file = reply.file
		if previous != nil {
			_ = previous.Close()
		}
		if reply.file != nil {
			go a.readPackets(reply.file)
		}
		return nil
	case <-s.stopped:
		a.disconnect(s)
		return errVPNPermission
	case <-timer.C:
		a.disconnect(s)
		return errors.New("Android VPN 未能及时配置网卡")
	}
}

func (a *vpnAdapter) disconnect(s *vpnSession) {
	if a.session != s {
		return
	}
	s.close()
	a.session = nil
	if a.file != nil {
		_ = a.file.Close()
		a.file = nil
	}
	for ip, peer := range a.peers {
		delete(a.peers, ip)
		close(peer.done)
	}
}

func (a *vpnAdapter) readPackets(file *os.File) {
	buffer := make([]byte, 1500)
	for {
		n, err := file.Read(buffer)
		a.mu.Lock()
		if a.file != file {
			a.mu.Unlock()
			return
		}
		if err != nil {
			a.disconnect(a.session)
			a.mu.Unlock()
			return
		}
		packet := parseVPNIPv4(buffer[:n])
		if packet != nil && packet.address(ipSource) == androidLocalIP {
			if peer := a.peers[packet.address(ipDestination)]; peer != nil {
				packet.rewriteAddress(ipSource, peer.localIP)
				select {
				case peer.packets <- append([]byte(nil), packet...):
				default: // A slow peer must not block packets for the other peers.
				}
			}
		}
		a.mu.Unlock()
	}
}

type vpnPeer struct {
	adapter           *vpnAdapter
	name              string
	localIP, remoteIP netip.Addr
	done              chan struct{}
	packets           chan []byte
}

func OpenPeer(ctx context.Context, name, localIP, remoteIP, cidr string) (Device, error) {
	local, localErr := netip.ParseAddr(localIP)
	remote, remoteErr := netip.ParseAddr(remoteIP)
	prefix, prefixErr := netip.ParsePrefix(cidr)
	if localErr != nil || remoteErr != nil || prefixErr != nil || prefix.Bits() != 24 ||
		!androidOverlay.Contains(prefix.Addr()) || !prefix.Contains(local) || !prefix.Contains(remote) ||
		local == remote || local == androidLocalIP || remote == androidLocalIP {
		return nil, errors.New("对端返回的 Gullix 虚拟地址无效")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	a := androidVPN
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, peer := range a.peers {
		if prefix.Contains(peer.remoteIP) {
			return nil, fmt.Errorf("Gullix 虚拟网段 %s 已被占用", prefix.Masked())
		}
	}
	peer := &vpnPeer{adapter: a, name: name, localIP: local, remoteIP: remote, done: make(chan struct{}), packets: make(chan []byte, 64)}
	a.peers[remote] = peer
	if err := a.replaceRoutes(); err != nil {
		delete(a.peers, remote)
		return nil, err
	}
	go func() {
		select {
		case <-ctx.Done():
			_ = peer.Close()
		case <-peer.done:
		}
	}()
	return peer, nil
}

func (p *vpnPeer) Name() string { return p.name }

func (p *vpnPeer) Read(buffer []byte) (int, error) {
	select {
	case <-p.done:
		return 0, os.ErrClosed
	case packet := <-p.packets:
		if len(packet) > len(buffer) {
			return 0, io.ErrShortBuffer
		}
		return copy(buffer, packet), nil
	}
}

func (p *vpnPeer) Write(buffer []byte) (int, error) {
	packet := parseVPNIPv4(buffer)
	if packet == nil || packet.address(ipSource) != p.remoteIP || packet.address(ipDestination) != p.localIP {
		// Peer traffic is accepted only for its negotiated address pair.
		return len(buffer), nil
	}
	packet.rewriteAddress(ipDestination, androidLocalIP)
	a := p.adapter
	var previous *os.File
	for {
		a.mu.Lock()
		file := a.file
		active := a.peers[p.remoteIP] == p
		a.mu.Unlock()
		if !active || file == nil || file == previous {
			return 0, os.ErrClosed
		}
		n, err := file.Write(packet)
		if !errors.Is(err, os.ErrClosed) || n > 0 {
			return n, err
		}
		previous = file // A route change may have replaced the descriptor.
	}
}

func (p *vpnPeer) Close() error {
	a := p.adapter
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.peers[p.remoteIP] != p {
		return nil
	}
	delete(a.peers, p.remoteIP)
	close(p.done)
	if err := a.replaceRoutes(); err != nil {
		if a.session != nil {
			a.disconnect(a.session)
		}
		return err
	}
	return nil
}
