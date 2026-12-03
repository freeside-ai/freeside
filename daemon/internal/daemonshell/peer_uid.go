package daemonshell

import "net"

// unixPeerUID reads the uid the kernel records for the other end of conn.
// It mirrors cmd/freesided's pairing peer check, which package main keeps
// to itself.
func unixPeerUID(conn *net.UnixConn) (uint32, error) {
	raw, err := conn.SyscallConn()
	if err != nil {
		return 0, err
	}
	var uid uint32
	var credErr error
	if err := raw.Control(func(fd uintptr) { uid, credErr = socketPeerUID(int(fd)) }); err != nil {
		return 0, err
	}
	return uid, credErr
}
