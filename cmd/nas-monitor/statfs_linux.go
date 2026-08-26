//go:build linux

package main

import "syscall"

type unixStatfs struct { blocks, bavail uint64 }

func (s *unixStatfs) read(path string) error {
	var stat syscall.Statfs_t
	if err := syscall.Statfs(path, &stat); err != nil { return err }
	s.blocks, s.bavail = stat.Blocks, stat.Bavail
	return nil
}
