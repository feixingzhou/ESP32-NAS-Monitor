//go:build linux

package main

import "syscall"

type unixStatfs struct{ blocks, bavail, blockSize uint64 }

func (s *unixStatfs) read(path string) error {
	var stat syscall.Statfs_t
	if err := syscall.Statfs(path, &stat); err != nil {
		return err
	}
	s.blocks, s.bavail, s.blockSize = stat.Blocks, stat.Bavail, uint64(stat.Bsize)
	return nil
}
