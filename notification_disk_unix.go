//go:build linux || darwin

package main

import "golang.org/x/sys/unix"

func diskAvailable(path string) (float64, bool) {
	var fs unix.Statfs_t
	if unix.Statfs(path, &fs) != nil || fs.Blocks == 0 {
		return 0, false
	}
	return 100 * float64(fs.Bavail) / float64(fs.Blocks), true
}
