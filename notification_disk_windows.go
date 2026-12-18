package main

import "golang.org/x/sys/windows"

func diskAvailable(path string) (float64, bool) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, false
	}
	var free, total uint64
	if windows.GetDiskFreeSpaceEx(p, &free, &total, nil) != nil || total == 0 {
		return 0, false
	}
	return 100 * float64(free) / float64(total), true
}
