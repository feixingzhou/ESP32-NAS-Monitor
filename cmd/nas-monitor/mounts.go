package main

import (
	"bufio"
	"os"
	"path"
	"sort"
	"strings"
)

type diskMount struct {
	path   string
	device string
	fsType string
	root   string
}

// Read kernel mount metadata only; never scan directory contents or devices.
func readMounts(path string) ([]diskMount, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var mounts []diskMount
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 4096), 1024*1024)
	decode := strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)
	for scanner.Scan() {
		parts := strings.SplitN(scanner.Text(), " - ", 2)
		if len(parts) != 2 {
			continue
		}
		left, right := strings.Fields(parts[0]), strings.Fields(parts[1])
		if len(left) < 6 || len(right) < 3 {
			continue
		}
		mounts = append(mounts, diskMount{path: decode.Replace(left[4]), device: left[2], fsType: right[0], root: decode.Replace(left[3])})
	}
	return mounts, scanner.Err()
}

func dataFilesystem(fs string) bool {
	switch fs {
	case "ext2", "ext3", "ext4", "btrfs", "xfs", "zfs", "vfat", "exfat", "ntfs", "ntfs3", "fuseblk", "fuse.ntfs-3g", "f2fs", "bcachefs":
		return true
	}
	return false
}

// Keep only container mounts that correspond to a real host data filesystem.
// A bind of an unmounted placeholder directory is itself a mount in the
// container, but it has no matching data-filesystem mount on the host (or a
// different root, as with btrfs subvolumes).
func verifyHostMounts(containerMounts, hostMounts []diskMount) []diskMount {
	var verified []diskMount
	for _, m := range containerMounts {
		for _, host := range hostMounts {
			if m.device == host.device && m.root == host.root && dataFilesystem(host.fsType) {
				verified = append(verified, m)
				break
			}
		}
	}
	return verified
}

func isDiskMount(mountPath string, mounts []diskMount) bool {
	mountPath = path.Clean(mountPath)
	for _, m := range mounts {
		if m.path == mountPath && dataFilesystem(m.fsType) {
			return true
		}
	}
	return false
}

// Explicit entries retain their numbered slots, including offline volumes.
// Auto entries discover distinct filesystems below a dedicated parent mount.
func resolveDiskPaths(specs []string, mounts []diskMount) []string {
	var paths []string
	seen := map[string]bool{}
	for _, spec := range specs {
		if !strings.HasPrefix(spec, "auto:") {
			for _, m := range mounts {
				if m.path == path.Clean(spec) {
					seen[m.device] = true
				}
			}
		}
	}
	for _, spec := range specs {
		if len(paths) == 6 {
			break
		}
		if !strings.HasPrefix(spec, "auto:") {
			paths = append(paths, spec)
			continue
		}
		root := path.Clean(strings.TrimPrefix(spec, "auto:"))
		var candidates []diskMount
		for _, m := range mounts {
			matches, _ := path.Match(root, m.path)
			if ((strings.ContainsAny(root, "*?[") && matches) || (!strings.ContainsAny(root, "*?[") && strings.HasPrefix(m.path, root+"/"))) && dataFilesystem(m.fsType) {
				candidates = append(candidates, m)
			}
		}
		sort.Slice(candidates, func(i, j int) bool { return candidates[i].path < candidates[j].path })
		for _, m := range candidates {
			if seen[m.device] || len(paths) == 6 {
				continue
			}
			seen[m.device] = true
			paths = append(paths, m.path)
		}
	}
	// Keep the protocol's six slots stable when disks disappear.
	for len(paths) < 6 {
		paths = append(paths, "")
	}
	return paths
}
