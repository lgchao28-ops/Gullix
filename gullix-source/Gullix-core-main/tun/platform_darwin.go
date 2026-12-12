package tun

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

const HostAliases = true

const macHelperCancelled = "GULLIX_TUN_CANCELLED"

const macAuthorizationScript = `on run argv
  set commandLine to "exec " & quoted form of (item 1 of argv) & " --macos-tun-helper " & quoted form of (item 2 of argv) & " " & quoted form of (item 3 of argv) & " " & quoted form of (item 4 of argv)
  try
    with timeout of 86400 seconds
      do shell script commandLine with administrator privileges
    end timeout
  on error messageText number errorNumber
    if errorNumber is -128 then return "GULLIX_TUN_CANCELLED"
    error messageText number errorNumber
  end try
end run`

var (
	macHelperConn   atomic.Pointer[net.UnixConn]
	macHelperLaunch sync.Mutex
	macHelperIO     sync.Mutex
	errMacTunAuth   = errors.New("macOS TUN authorization required")
)

func StartPlatform(ctx context.Context) error {
	context.AfterFunc(ctx, func() {
		if conn := macHelperConn.Swap(nil); conn != nil {
			_ = conn.Close()
		}
	})
	return nil
}

func Ready() bool { return os.Geteuid() == 0 || macHelperConn.Load() != nil }

func CheckPermission(ctx context.Context) error {
	if Ready() {
		return nil
	}
	macHelperLaunch.Lock()
	defer macHelperLaunch.Unlock()
	if Ready() {
		return nil
	}
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	return authorizeMacHelper(ctx, macHelperCommand(executable))
}

func macHelperCommand(executable string) func(string, string, string) *exec.Cmd {
	return func(socket, uid, pid string) *exec.Cmd {
		return exec.Command("/usr/bin/osascript", "-e", macAuthorizationScript, executable, socket, uid, pid)
	}
}

func authorizeMacHelper(ctx context.Context, launch func(socket, uid, pid string) *exec.Cmd) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	// Darwin UNIX sockets have a short path limit. A private directory under
	// the sticky temp directory also protects the listener from other users.
	dir, err := os.MkdirTemp("/tmp", "gullix-tun-")
	if err != nil {
		return fmt.Errorf("macOS TUN helper start failed: %w", err)
	}
	defer os.Remove(dir)
	socket := filepath.Join(dir, "control")
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		return fmt.Errorf("macOS TUN helper start failed: %w", err)
	}
	defer listener.Close()

	var output bytes.Buffer
	cmd := launch(socket, strconv.Itoa(os.Geteuid()), strconv.Itoa(os.Getpid()))
	cmd.Dir = "/"
	cmd.Stdout, cmd.Stderr = &output, &output
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("macOS TUN helper start failed: %w", err)
	}
	done := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(done)
		_ = listener.Close()
	}()
	stop := context.AfterFunc(ctx, func() { _ = listener.Close() })
	defer stop()
	for {
		conn, err := listener.AcceptUnix()
		if err != nil {
			select {
			case <-done:
				if strings.Contains(output.String(), macHelperCancelled) {
					return errors.New("macOS TUN authorization cancelled")
				}
				return fmt.Errorf("macOS TUN helper start failed: %s", strings.TrimSpace(output.String()))
			default:
				_ = cmd.Process.Kill()
				if ctx.Err() != nil {
					return fmt.Errorf("macOS TUN authorization timed out: %w", ctx.Err())
				}
				return fmt.Errorf("macOS TUN helper start failed: %w", err)
			}
		}
		if !macHelperPeer(conn, 0, 0) {
			_ = conn.Close()
			continue
		}
		if err := ctx.Err(); err != nil {
			_ = conn.Close()
			return fmt.Errorf("macOS TUN authorization timed out: %w", err)
		}
		macHelperConn.Store(conn)
		go func() {
			<-done
			macHelperConn.CompareAndSwap(conn, nil)
			_ = conn.Close()
		}()
		return nil
	}
}

func requestMacHelper(request macHelperRequest) (int, error) {
	if !request.valid() {
		return -1, errors.New("invalid Gullix TUN parameters")
	}
	macHelperIO.Lock()
	defer macHelperIO.Unlock()
	conn := macHelperConn.Load()
	if conn == nil {
		return -1, errMacTunAuth
	}
	fd, err := exchangeMacHelper(conn, request)
	if err != nil {
		var reported macHelperFailure
		if errors.As(err, &reported) {
			return -1, reported
		}
		macHelperConn.CompareAndSwap(conn, nil)
		_ = conn.Close()
		return -1, fmt.Errorf("macOS TUN helper communication failed: %w", err)
	}
	return fd, nil
}

type macHelperFailure string

func (e macHelperFailure) Error() string { return string(e) }

func exchangeMacHelper(conn *net.UnixConn, request macHelperRequest) (int, error) {
	if err := conn.SetDeadline(time.Now().Add(8 * time.Second)); err != nil {
		return -1, err
	}
	if err := json.NewEncoder(conn).Encode(request); err != nil {
		return -1, err
	}
	status := make([]byte, 1)
	control := make([]byte, unix.CmsgSpace(4))
	// Serialize receipt and marking the transferred descriptor close-on-exec.
	// The helper sends at most one FD and the socket deadline bounds this read.
	syscall.ForkLock.RLock()
	n, size, flags, _, err := conn.ReadMsgUnix(status, control)
	fd, rightsErr := macHelperFD(control[:size])
	syscall.ForkLock.RUnlock()
	if err != nil || rightsErr != nil || n != 1 || flags&unix.MSG_CTRUNC != 0 {
		if fd >= 0 {
			_ = unix.Close(fd)
		}
		return -1, errors.New("invalid macOS TUN helper reply")
	}
	if status[0] == 0 && (fd >= 0) == (request.Action == "open") {
		return fd, nil
	}
	if fd >= 0 {
		_ = unix.Close(fd)
	}
	if status[0] == 1 {
		line, err := bufio.NewReaderSize(conn, macHelperLineLimit).ReadSlice('\n')
		var detail string
		if err == nil && json.Unmarshal(line, &detail) == nil {
			return -1, macHelperFailure(detail)
		}
	}
	return -1, errors.New("invalid macOS TUN helper reply")
}

func macHelperFD(data []byte) (int, error) {
	if len(data) == 0 {
		return -1, nil
	}
	messages, err := unix.ParseSocketControlMessage(data)
	if err != nil {
		return -1, err
	}
	var fds []int
	for _, message := range messages {
		rights, err := unix.ParseUnixRights(&message)
		if err == nil {
			fds = append(fds, rights...)
		}
	}
	if len(fds) == 1 {
		unix.CloseOnExec(fds[0])
		return fds[0], nil
	}
	for _, fd := range fds {
		_ = unix.Close(fd)
	}
	return -1, errors.New("expected one utun descriptor")
}

func OpenPeer(ctx context.Context, name, localIP, _ string, cidr string) (Device, error) {
	return OpenTun(ctx, name, localIP, cidr)
}

func OpenExitPeer(context.Context, string, string, string, string) (Device, error) {
	return nil, errors.New("当前平台不提供 Android 出口设备")
}

func EnableExitRoute(Device, []net.IP) error {
	return errors.New("当前平台不提供 Windows 全流量路由")
}

func AddHost(ip, hostname string) error {
	if os.Geteuid() == 0 {
		return addHost(ip, hostname)
	}
	_, err := requestMacHelper(macHelperRequest{Action: "alias", IP: ip, Host: hostname})
	return err
}

func RemoveHost(hostname string) error {
	if os.Geteuid() == 0 {
		return removeHost(hostname)
	}
	_, err := requestMacHelper(macHelperRequest{Action: "unalias", Host: hostname})
	return err
}
