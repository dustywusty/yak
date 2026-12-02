package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/xml"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"syscall"
	"time"
)

const boardHost = "yak.localhost"
const boardOrigin = "http://" + boardHost

func ipv6Unavailable(err error) bool {
	return errors.Is(err, syscall.EAFNOSUPPORT) || errors.Is(err, syscall.EADDRNOTAVAIL)
}

func isBoardAlias(endpoint string) bool {
	u, err := url.Parse(endpoint)
	return err == nil && u.Scheme == "http" && u.User == nil && u.Hostname() == boardHost
}

func dialLocal(ctx context.Context, network, address string) (net.Conn, error) {
	if host, port, err := net.SplitHostPort(address); err == nil && host == boardHost {
		address = net.JoinHostPort("127.0.0.1", port)
	}
	return (&net.Dialer{}).DialContext(ctx, network, address)
}

// macOS can reserve an explicit loopback socket through the user's launchd
// domain. Its built-in nc forwards accepted connections to this process.
// Register the job only while this board runs, with no login item or sudo.
func listenBoardAlias(dir string) ([]net.Listener, func(), error) {
	ln, err := net.Listen("tcp4", "127.0.0.1:80")
	if err == nil {
		v6, err := net.Listen("tcp6", "[::1]:80")
		if ipv6Unavailable(err) {
			return []net.Listener{ln}, func() { _ = ln.Close() }, nil
		}
		if err != nil {
			_ = ln.Close()
			return nil, nil, err
		}
		return []net.Listener{ln, v6}, func() { _ = ln.Close(); _ = v6.Close() }, nil
	}
	if runtime.GOOS != "darwin" || !(errors.Is(err, syscall.EACCES) || errors.Is(err, syscall.EADDRINUSE)) {
		return nil, nil, err
	}
	sum := sha256.Sum256([]byte(dir))
	label := fmt.Sprintf("local.yak.board.%x", sum[:12])
	domain := "gui/" + strconv.Itoa(os.Getuid())
	service := domain + "/" + label
	launchctl := func(args ...string) error {
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		defer cancel()
		return exec.CommandContext(ctx, "/bin/launchctl", args...).Run()
	}
	// Holding this data directory's server lock proves that its previous
	// board has stopped, even if it exited before unloading its socket.
	_ = launchctl("bootout", service)
	tmp, err := os.MkdirTemp("/tmp", "yak-local-")
	if err != nil {
		return nil, nil, err
	}
	socket := filepath.Join(tmp, "board.sock")
	ln, err = net.Listen("unix", socket)
	if err != nil {
		_ = os.RemoveAll(tmp)
		return nil, nil, err
	}
	cleanup := func() { _ = ln.Close(); _ = os.RemoveAll(tmp) }
	var escaped bytes.Buffer
	_ = xml.EscapeText(&escaped, []byte(socket))
	plist := fmt.Sprintf(`<plist version="1.0"><dict>
<key>Label</key><string>%s</string>
<key>ProgramArguments</key><array><string>/usr/bin/nc</string><string>-U</string><string>%s</string></array>
<key>inetdCompatibility</key><dict><key>Wait</key><false/></dict>
<key>Sockets</key><dict><key>Listeners</key><array><dict>
<key>SockFamily</key><string>IPv4</string><key>SockNodeName</key><string>127.0.0.1</string>
<key>SockServiceName</key><string>80</string></dict><dict>
<key>SockFamily</key><string>IPv6</string><key>SockNodeName</key><string>::1</string>
<key>SockServiceName</key><string>80</string></dict></array></dict></dict></plist>`, label, escaped.String())
	path := filepath.Join(tmp, "board.plist")
	if err = os.WriteFile(path, []byte(plist), 0600); err == nil {
		err = launchctl("bootstrap", domain, path)
	}
	if err != nil {
		cleanup()
		return nil, nil, err
	}
	return []net.Listener{ln}, func() { _ = launchctl("bootout", service); cleanup() }, nil
}
