//go:build android

package tun

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"net"
	"net/netip"
	"os"
	"sync"
	"sync/atomic"
	"time"
)

const (
	exitPacketQueue   = 256
	exitMaxSegment    = 1200
	exitMaxBuffered   = 128 * 1024
	exitFlowIdle      = 2 * time.Minute
	exitTCPWindow     = 65535
	exitTCPFlagFIN    = 0x01
	exitTCPFlagSYN    = 0x02
	exitTCPFlagRST    = 0x04
	exitTCPFlagPSH    = 0x08
	exitTCPFlagACK    = 0x10
	exitTCPFlagURG    = 0x20
	exitTCPFlagECE    = 0x40
	exitTCPFlagCWR    = 0x80
	exitUDPHeaderSize = 8
)

var exitPacketID atomic.Uint32

// OpenExitPeer creates the Android side of a user-space IPv4 gateway. Packets
// written to the device must come from remoteIP. TCP and UDP destinations are
// opened through the Android process's normal network namespace. Packets read
// from the device are addressed back to remoteIP so they can be sent over the
// Gullix data stream to the Windows peer.
func OpenExitPeer(ctx context.Context, name, localIP, remoteIP, cidr string) (Device, error) {
	local, err := netip.ParseAddr(localIP)
	if err != nil || !local.Is4() {
		return nil, errors.New("Android 出口网关地址无效")
	}
	remote, err := netip.ParseAddr(remoteIP)
	if err != nil || !remote.Is4() || remote == local {
		return nil, errors.New("Android 出口对端地址无效")
	}
	prefix, err := netip.ParsePrefix(cidr)
	if err != nil || !prefix.Addr().Is4() || !prefix.Contains(local) || !prefix.Contains(remote) {
		return nil, errors.New("Android 出口虚拟网段无效")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	peerCtx, cancel := context.WithCancel(ctx)
	p := &exitPeer{
		ctx:      peerCtx,
		cancel:   cancel,
		name:     name,
		localIP:  local,
		remoteIP: remote,
		packets:  make(chan []byte, exitPacketQueue),
		done:     make(chan struct{}),
		tcp:      make(map[exitTCPKey]*exitTCPFlow),
		udp:      make(map[exitUDPKey]*exitUDPFlow),
	}
	go p.expireFlows()
	androidVPN.mu.Lock()
	activeSession := androidVPN.session
	androidVPN.mu.Unlock()
	if activeSession != nil {
		go func() {
			select {
			case <-activeSession.stopped:
				_ = p.Close()
			case <-peerCtx.Done():
			case <-p.done:
			}
		}()
	}
	return p, nil
}

type exitPeer struct {
	ctx      context.Context
	cancel   context.CancelFunc
	name     string
	localIP  netip.Addr
	remoteIP netip.Addr

	mu      sync.Mutex
	done    chan struct{}
	closed  sync.Once
	packets chan []byte
	tcp     map[exitTCPKey]*exitTCPFlow
	udp     map[exitUDPKey]*exitUDPFlow
}

func (p *exitPeer) Name() string { return p.name }

func (p *exitPeer) Read(buffer []byte) (int, error) {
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

func (p *exitPeer) Write(buffer []byte) (int, error) {
	packet, ok := parseExitIPv4(buffer)
	if !ok || packet.src != p.remoteIP {
		return len(buffer), nil
	}
	switch packet.proto {
	case ipTCP:
		p.handleTCP(packet)
	case ipUDP:
		p.handleUDP(packet)
	}
	return len(buffer), nil
}

func (p *exitPeer) Close() error {
	p.closed.Do(func() {
		p.cancel()
		close(p.done)

		p.mu.Lock()
		tcp := make([]*exitTCPFlow, 0, len(p.tcp))
		for _, flow := range p.tcp {
			tcp = append(tcp, flow)
		}
		udp := make([]*exitUDPFlow, 0, len(p.udp))
		for _, flow := range p.udp {
			udp = append(udp, flow)
		}
		p.tcp = make(map[exitTCPKey]*exitTCPFlow)
		p.udp = make(map[exitUDPKey]*exitUDPFlow)
		p.mu.Unlock()

		for _, flow := range tcp {
			flow.close()
		}
		for _, flow := range udp {
			flow.close()
		}
	})
	return nil
}

func (p *exitPeer) enqueue(packet []byte) {
	if len(packet) == 0 {
		return
	}
	select {
	case <-p.done:
		return
	default:
	}
	select {
	case p.packets <- packet:
	case <-p.done:
	default:
		// A slow Gullix stream must not block Android's network sockets.
	}
}

func (p *exitPeer) expireFlows() {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			deadline := time.Now().Add(-exitFlowIdle)
			p.mu.Lock()
			var expiredTCP []*exitTCPFlow
			for key, flow := range p.tcp {
				if flow.expired(deadline) {
					delete(p.tcp, key)
					expiredTCP = append(expiredTCP, flow)
				}
			}
			var expiredUDP []*exitUDPFlow
			for key, flow := range p.udp {
				if flow.expired(deadline) {
					delete(p.udp, key)
					expiredUDP = append(expiredUDP, flow)
				}
			}
			p.mu.Unlock()
			for _, flow := range expiredTCP {
				flow.close()
			}
			for _, flow := range expiredUDP {
				flow.close()
			}
		case <-p.done:
			return
		case <-p.ctx.Done():
			_ = p.Close()
			return
		}
	}
}

type exitIPv4Packet struct {
	src     netip.Addr
	dst     netip.Addr
	proto   byte
	payload []byte
}

func parseExitIPv4(buffer []byte) (exitIPv4Packet, bool) {
	ip := parseVPNIPv4(buffer)
	if ip == nil || binary.BigEndian.Uint16(ip[6:8])&0x3fff != 0 {
		return exitIPv4Packet{}, false
	}
	headerSize := int(ip[0]&15) * 4
	if headerSize != 20 {
		return exitIPv4Packet{}, false
	}
	payload := ip[headerSize:]
	switch ip[9] {
	case ipTCP:
		if _, ok := parseExitTCP(payload); !ok {
			return exitIPv4Packet{}, false
		}
	case ipUDP:
		if _, ok := parseExitUDP(payload); !ok {
			return exitIPv4Packet{}, false
		}
	default:
		return exitIPv4Packet{}, false
	}
	return exitIPv4Packet{
		src:     ip.address(ipSource),
		dst:     ip.address(ipDestination),
		proto:   ip[9],
		payload: payload,
	}, true
}

type exitTCPPacket struct {
	srcPort uint16
	dstPort uint16
	seq     uint32
	ack     uint32
	flags   byte
	payload []byte
}

func parseExitTCP(buffer []byte) (exitTCPPacket, bool) {
	if len(buffer) < 20 {
		return exitTCPPacket{}, false
	}
	headerSize := int(buffer[12]>>4) * 4
	if headerSize < 20 || headerSize > len(buffer) {
		return exitTCPPacket{}, false
	}
	return exitTCPPacket{
		srcPort: binary.BigEndian.Uint16(buffer[0:2]),
		dstPort: binary.BigEndian.Uint16(buffer[2:4]),
		seq:     binary.BigEndian.Uint32(buffer[4:8]),
		ack:     binary.BigEndian.Uint32(buffer[8:12]),
		flags:   buffer[13],
		payload: buffer[headerSize:],
	}, true
}

type exitUDPPacket struct {
	srcPort uint16
	dstPort uint16
	payload []byte
}

func parseExitUDP(buffer []byte) (exitUDPPacket, bool) {
	if len(buffer) < exitUDPHeaderSize {
		return exitUDPPacket{}, false
	}
	length := int(binary.BigEndian.Uint16(buffer[4:6]))
	if length < exitUDPHeaderSize || length > len(buffer) {
		return exitUDPPacket{}, false
	}
	return exitUDPPacket{
		srcPort: binary.BigEndian.Uint16(buffer[0:2]),
		dstPort: binary.BigEndian.Uint16(buffer[2:4]),
		payload: buffer[exitUDPHeaderSize:length],
	}, true
}

type exitTCPKey struct {
	clientPort uint16
	dstIP      netip.Addr
	dstPort    uint16
}

type exitTCPState uint8

const (
	exitTCPSynReceived exitTCPState = iota + 1
	exitTCPEstablished
)

type exitTCPFlow struct {
	peer *exitPeer
	key  exitTCPKey
	dst  netip.Addr

	mu            sync.Mutex
	state         exitTCPState
	clientNext    uint32
	serverNext    uint32
	serverPending []byte
	clientClosed  bool
	serverClosed  bool
	lastActivity  time.Time
	conn          *net.TCPConn
	writeCh       chan []byte
	connected     chan struct{}
	closed        chan struct{}
	closeOnce     sync.Once
}

func (p *exitPeer) handleTCP(packet exitIPv4Packet) {
	tcp, ok := parseExitTCP(packet.payload)
	if !ok || tcp.srcPort == 0 || tcp.dstPort == 0 {
		return
	}
	key := exitTCPKey{clientPort: tcp.srcPort, dstIP: packet.dst, dstPort: tcp.dstPort}
	p.mu.Lock()
	flow := p.tcp[key]
	if flow == nil && tcp.flags&exitTCPFlagSYN != 0 && tcp.flags&exitTCPFlagACK == 0 {
		flow = &exitTCPFlow{
			peer:         p,
			key:          key,
			dst:          packet.dst,
			state:        exitTCPSynReceived,
			clientNext:   tcp.seq + 1,
			serverNext:   exitTCPInitialSequence(),
			lastActivity: time.Now(),
			writeCh:      make(chan []byte, 64),
			connected:    make(chan struct{}),
			closed:       make(chan struct{}),
		}
		p.tcp[key] = flow
		p.mu.Unlock()
		flow.sendSYNACK()
		go flow.connect()
		return
	}
	p.mu.Unlock()
	if flow == nil {
		return
	}
	flow.handle(tcp)
}

func exitTCPInitialSequence() uint32 {
	var value [4]byte
	if _, err := rand.Read(value[:]); err == nil {
		return binary.BigEndian.Uint32(value[:])
	}
	return uint32(time.Now().UnixNano())
}

func (f *exitTCPFlow) sendSYNACK() {
	f.mu.Lock()
	seq := f.serverNext
	ack := f.clientNext
	f.serverNext++
	f.lastActivity = time.Now()
	f.mu.Unlock()
	f.peer.enqueue(buildExitTCPPacket(f.dst, f.peer.remoteIP, f.key.dstPort, f.key.clientPort, seq, ack, exitTCPFlagSYN|exitTCPFlagACK, nil))
}

func (f *exitTCPFlow) connect() {
	conn, err := net.DialTCP("tcp4", nil, &net.TCPAddr{IP: f.dst.AsSlice(), Port: int(f.key.dstPort)})
	if err != nil {
		f.sendResetAndClose()
		return
	}
	f.mu.Lock()
	select {
	case <-f.closed:
		f.mu.Unlock()
		_ = conn.Close()
		return
	default:
	}
	f.conn = conn
	close(f.connected)
	f.mu.Unlock()
	go f.readRemote()
	go f.writeRemote()
}

func (f *exitTCPFlow) handle(tcp exitTCPPacket) {
	if tcp.flags&exitTCPFlagRST != 0 {
		f.close()
		return
	}
	f.mu.Lock()
	if f.closedState() {
		f.mu.Unlock()
		return
	}
	f.lastActivity = time.Now()
	state := f.state
	wasSynReceived := state == exitTCPSynReceived
	serverNext := f.serverNext
	clientNext := f.clientNext
	if state == exitTCPSynReceived && tcp.flags&exitTCPFlagSYN != 0 {
		f.mu.Unlock()
		f.sendSYNACK()
		return
	}
	if state == exitTCPSynReceived && tcp.flags&exitTCPFlagACK != 0 && tcp.seq == clientNext && tcp.ack == serverNext {
		f.state = exitTCPEstablished
		state = exitTCPEstablished
	}
	if tcp.seq != f.clientNext {
		ack := f.clientNext
		seq := f.serverNext
		f.mu.Unlock()
		f.peer.enqueue(buildExitTCPPacket(f.dst, f.peer.remoteIP, f.key.dstPort, f.key.clientPort, seq, ack, exitTCPFlagACK, nil))
		return
	}
	if len(tcp.payload) != 0 {
		f.clientNext += uint32(len(tcp.payload))
		payload := append([]byte(nil), tcp.payload...)
		select {
		case f.writeCh <- payload:
		default:
			f.mu.Unlock()
			f.sendResetAndClose()
			return
		}
	}
	if tcp.flags&exitTCPFlagFIN != 0 {
		f.clientNext++
		f.clientClosed = true
		if f.conn != nil {
			_ = f.conn.Close()
		}
	}
	ack := f.clientNext
	seq := f.serverNext
	shouldAck := len(tcp.payload) != 0 || tcp.flags&exitTCPFlagFIN != 0 || state == exitTCPSynReceived
	shouldClose := f.clientClosed && f.serverClosed
	f.mu.Unlock()
	if wasSynReceived && tcp.flags&exitTCPFlagACK != 0 {
		f.flushServerPending()
	}
	if shouldAck {
		f.peer.enqueue(buildExitTCPPacket(f.dst, f.peer.remoteIP, f.key.dstPort, f.key.clientPort, seq, ack, exitTCPFlagACK, nil))
	}
	if shouldClose {
		f.close()
	}
}

func (f *exitTCPFlow) closedState() bool {
	select {
	case <-f.closed:
		return true
	default:
		return false
	}
}

func (f *exitTCPFlow) writeRemote() {
	select {
	case <-f.connected:
	case <-f.closed:
		return
	}
	for {
		select {
		case payload := <-f.writeCh:
			f.mu.Lock()
			conn := f.conn
			f.lastActivity = time.Now()
			f.mu.Unlock()
			if conn == nil {
				return
			}
			if _, err := conn.Write(payload); err != nil {
				f.sendResetAndClose()
				return
			}
		case <-f.closed:
			return
		}
	}
}

func (f *exitTCPFlow) readRemote() {
	buffer := make([]byte, 32*1024)
	for {
		f.mu.Lock()
		conn := f.conn
		f.mu.Unlock()
		if conn == nil {
			return
		}
		_ = conn.SetReadDeadline(time.Now().Add(exitFlowIdle))
		n, err := conn.Read(buffer)
		if n > 0 {
			f.emitServerData(buffer[:n])
		}
		if err != nil {
			f.finishRemote()
			return
		}
	}
}

func (f *exitTCPFlow) emitServerData(data []byte) {
	f.mu.Lock()
	if f.closedState() {
		f.mu.Unlock()
		return
	}
	if f.state != exitTCPEstablished {
		if len(f.serverPending)+len(data) <= exitMaxBuffered {
			f.serverPending = append(f.serverPending, data...)
		}
		f.mu.Unlock()
		return
	}
	packets := f.takeServerDataLocked(data)
	f.mu.Unlock()
	for _, packet := range packets {
		f.peer.enqueue(packet)
	}
}

func (f *exitTCPFlow) flushServerPending() {
	f.mu.Lock()
	if len(f.serverPending) == 0 || f.closedState() || f.state != exitTCPEstablished {
		f.mu.Unlock()
		return
	}
	data := append([]byte(nil), f.serverPending...)
	f.serverPending = nil
	packets := f.takeServerDataLocked(data)
	f.mu.Unlock()
	for _, packet := range packets {
		f.peer.enqueue(packet)
	}
}

func (f *exitTCPFlow) takeServerDataLocked(data []byte) [][]byte {
	packets := make([][]byte, 0, (len(data)+exitMaxSegment-1)/exitMaxSegment)
	for len(data) != 0 {
		size := len(data)
		if size > exitMaxSegment {
			size = exitMaxSegment
		}
		payload := append([]byte(nil), data[:size]...)
		packets = append(packets, buildExitTCPPacket(f.dst, f.peer.remoteIP, f.key.dstPort, f.key.clientPort, f.serverNext, f.clientNext, exitTCPFlagACK|exitTCPFlagPSH, payload))
		f.serverNext += uint32(size)
		data = data[size:]
	}
	return packets
}

func (f *exitTCPFlow) finishRemote() {
	f.mu.Lock()
	if f.closedState() || f.serverClosed {
		f.mu.Unlock()
		return
	}
	f.serverClosed = true
	seq := f.serverNext
	f.serverNext++
	ack := f.clientNext
	f.lastActivity = time.Now()
	f.mu.Unlock()
	f.peer.enqueue(buildExitTCPPacket(f.dst, f.peer.remoteIP, f.key.dstPort, f.key.clientPort, seq, ack, exitTCPFlagFIN|exitTCPFlagACK, nil))
}

func (f *exitTCPFlow) sendResetAndClose() {
	f.mu.Lock()
	if f.closedState() {
		f.mu.Unlock()
		return
	}
	seq := f.serverNext
	ack := f.clientNext
	f.mu.Unlock()
	f.peer.enqueue(buildExitTCPPacket(f.dst, f.peer.remoteIP, f.key.dstPort, f.key.clientPort, seq, ack, exitTCPFlagRST|exitTCPFlagACK, nil))
	f.close()
}

func (f *exitTCPFlow) expired(deadline time.Time) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lastActivity.Before(deadline)
}

func (f *exitTCPFlow) close() {
	f.closeOnce.Do(func() {
		close(f.closed)
		f.mu.Lock()
		conn := f.conn
		f.conn = nil
		f.mu.Unlock()
		if conn != nil {
			_ = conn.Close()
		}
		f.peer.mu.Lock()
		if f.peer.tcp[f.key] == f {
			delete(f.peer.tcp, f.key)
		}
		f.peer.mu.Unlock()
	})
}

type exitUDPKey struct {
	clientPort uint16
	dstIP      netip.Addr
	dstPort    uint16
}

type exitUDPFlow struct {
	peer         *exitPeer
	key          exitUDPKey
	dst          netip.Addr
	conn         *net.UDPConn
	lastActivity atomic.Int64
	closeOnce    sync.Once
	closed       chan struct{}
}

func (p *exitPeer) handleUDP(packet exitIPv4Packet) {
	udp, ok := parseExitUDP(packet.payload)
	if !ok || udp.srcPort == 0 || udp.dstPort == 0 {
		return
	}
	key := exitUDPKey{clientPort: udp.srcPort, dstIP: packet.dst, dstPort: udp.dstPort}
	p.mu.Lock()
	flow := p.udp[key]
	if flow == nil {
		conn, err := net.DialUDP("udp4", nil, &net.UDPAddr{IP: packet.dst.AsSlice(), Port: int(udp.dstPort)})
		if err != nil {
			p.mu.Unlock()
			return
		}
		flow = &exitUDPFlow{
			peer:   p,
			key:    key,
			dst:    packet.dst,
			conn:   conn,
			closed: make(chan struct{}),
		}
		flow.lastActivity.Store(time.Now().UnixNano())
		p.udp[key] = flow
		go flow.readRemote()
	}
	flow.lastActivity.Store(time.Now().UnixNano())
	conn := flow.conn
	p.mu.Unlock()
	if _, err := conn.Write(udp.payload); err != nil {
		flow.close()
	}
}

func (f *exitUDPFlow) readRemote() {
	buffer := make([]byte, 64*1024)
	for {
		_ = f.conn.SetReadDeadline(time.Now().Add(exitFlowIdle))
		n, _, err := f.conn.ReadFromUDP(buffer)
		if n > 0 {
			f.lastActivity.Store(time.Now().UnixNano())
			f.peer.enqueue(buildExitUDPPacket(f.dst, f.peer.remoteIP, f.key.dstPort, f.key.clientPort, buffer[:n]))
		}
		if err != nil {
			f.close()
			return
		}
	}
}

func (f *exitUDPFlow) expired(deadline time.Time) bool {
	return time.Unix(0, f.lastActivity.Load()).Before(deadline)
}

func (f *exitUDPFlow) close() {
	f.closeOnce.Do(func() {
		close(f.closed)
		_ = f.conn.Close()
		f.peer.mu.Lock()
		if f.peer.udp[f.key] == f {
			delete(f.peer.udp, f.key)
		}
		f.peer.mu.Unlock()
	})
}

func buildExitIPv4Packet(src, dst netip.Addr, proto byte, payload []byte) []byte {
	packet := make([]byte, 20+len(payload))
	packet[0] = 0x45
	binary.BigEndian.PutUint16(packet[2:4], uint16(len(packet)))
	binary.BigEndian.PutUint16(packet[4:6], uint16(exitPacketID.Add(1)))
	packet[8] = 64
	packet[9] = proto
	srcBytes := src.As4()
	dstBytes := dst.As4()
	copy(packet[12:16], srcBytes[:])
	copy(packet[16:20], dstBytes[:])
	copy(packet[20:], payload)
	binary.BigEndian.PutUint16(packet[10:12], ipChecksum(packet[:20]))
	return packet
}

func buildExitTCPPacket(src, dst netip.Addr, srcPort, dstPort uint16, seq, ack uint32, flags byte, payload []byte) []byte {
	segment := make([]byte, 20+len(payload))
	binary.BigEndian.PutUint16(segment[0:2], srcPort)
	binary.BigEndian.PutUint16(segment[2:4], dstPort)
	binary.BigEndian.PutUint32(segment[4:8], seq)
	binary.BigEndian.PutUint32(segment[8:12], ack)
	segment[12] = 5 << 4
	segment[13] = flags
	binary.BigEndian.PutUint16(segment[14:16], exitTCPWindow)
	copy(segment[20:], payload)
	binary.BigEndian.PutUint16(segment[16:18], exitTransportChecksum(src, dst, ipTCP, segment))
	return buildExitIPv4Packet(src, dst, ipTCP, segment)
}

func buildExitUDPPacket(src, dst netip.Addr, srcPort, dstPort uint16, payload []byte) []byte {
	segment := make([]byte, exitUDPHeaderSize+len(payload))
	binary.BigEndian.PutUint16(segment[0:2], srcPort)
	binary.BigEndian.PutUint16(segment[2:4], dstPort)
	binary.BigEndian.PutUint16(segment[4:6], uint16(len(segment)))
	copy(segment[8:], payload)
	checksum := exitTransportChecksum(src, dst, ipUDP, segment)
	if checksum == 0 {
		checksum = math.MaxUint16
	}
	binary.BigEndian.PutUint16(segment[6:8], checksum)
	return buildExitIPv4Packet(src, dst, ipUDP, segment)
}

func exitTransportChecksum(src, dst netip.Addr, proto byte, segment []byte) uint16 {
	pseudo := make([]byte, 12+len(segment))
	srcBytes := src.As4()
	dstBytes := dst.As4()
	copy(pseudo[0:4], srcBytes[:])
	copy(pseudo[4:8], dstBytes[:])
	pseudo[9] = proto
	binary.BigEndian.PutUint16(pseudo[10:12], uint16(len(segment)))
	copy(pseudo[12:], segment)
	return ipChecksum(pseudo)
}
