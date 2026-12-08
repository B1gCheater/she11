//go:build windows

package fileinspect

import (
	"os"
	"strings"

	"golang.org/x/sys/windows"
)

// listRoots enumerates mounted drive letters. Empty card readers and other
// absent devices are skipped because os.Stat fails on them.
func listRoots() ([]Root, error) {
	var out []Root
	for c := 'A'; c <= 'Z'; c++ {
		path := string(c) + ":\\"
		info, err := os.Stat(path)
		if err != nil || !info.IsDir() {
			continue
		}
		root := Root{Name: string(c) + ":", Path: path, Kind: KindDrive}
		if p, err := windows.UTF16PtrFromString(path); err == nil {
			var freeAvailable, total, totalFree uint64
			if windows.GetDiskFreeSpaceEx(p, &freeAvailable, &total, &totalFree) == nil {
				root.Total, root.Free = int64(total), int64(totalFree)
			}
			var label [261]uint16
			var serial, maxComponent, flags uint32
			var fsName [261]uint16
			if windows.GetVolumeInformation(p, &label[0], uint32(len(label)),
				&serial, &maxComponent, &flags, &fsName[0], uint32(len(fsName))) == nil {
				root.Label = strings.TrimRight(windows.UTF16ToString(label[:]), "\x00")
			}
		}
		out = append(out, root)
	}
	return out, nil
}
