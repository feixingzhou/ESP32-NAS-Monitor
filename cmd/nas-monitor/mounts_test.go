package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestMountDiscovery(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mountinfo")
	data := "20 1 8:1 / /host/disks/disk1 ro - ext4 /dev/sda1 ro\n" +
		"21 1 8:2 / /host/external/new\\040disk ro - btrfs /dev/sdb1 ro\n" +
		"22 1 8:2 /sub /host/external/duplicate ro - btrfs /dev/sdb1 ro\n" +
		"23 1 0:5 / /host/external/tmp ro - tmpfs tmpfs ro\n"
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	mounts, err := readMounts(path)
	if err != nil {
		t.Fatal(err)
	}
	if mounts[1].path != "/host/external/new disk" {
		t.Fatalf("escaped path: %+v", mounts[1])
	}
	paths := resolveDiskPaths([]string{"/host/disks/disk1", "/host/disks/missing", "auto:/host/external"}, mounts)
	if len(paths) != 6 || paths[1] != "/host/disks/missing" || paths[2] != "/host/external/duplicate" || paths[3] != "" {
		t.Fatalf("unexpected slots: %v", paths)
	}
	if isDiskMount("/host/external", mounts) || isDiskMount("/host/external/tmp", mounts) {
		t.Fatal("accepted parent or pseudo filesystem")
	}
	// A replacement with a different ID is discovered on the next sample.
	paths = resolveDiskPaths([]string{"auto:/host/external"}, []diskMount{{path: "/host/external/replacement", device: "8:9", fsType: "ext4"}})
	if paths[0] != "/host/external/replacement" {
		t.Fatal(paths)
	}
	paths = resolveDiskPaths([]string{"auto:/host/external"}, nil)
	if len(paths) != 6 || paths[0] != "" {
		t.Fatal(paths)
	}
}

func TestUGOSVerifiedMountLayout(t *testing.T) {
	hostData := "100 1 0:50 / / rw,relatime shared:1 - overlay overlay rw\n" +
		"101 1 253:3 / /volume1 rw,relatime shared:2 - btrfs /dev/mapper/ug_pool1-volume1 rw\n" +
		"102 1 253:4 / /volume2 rw,relatime shared:3 - btrfs /dev/mapper/ug_pool2-volume1 rw\n" +
		"103 1 253:4 /@home /home rw,relatime shared:3 - btrfs /dev/mapper/ug_pool2-volume1 rw\n" +
		"104 1 253:5 / /volume3 rw,relatime shared:4 - btrfs /dev/mapper/ug_pool3-volume1 rw\n" +
		"105 1 8:18 / /mnt/@ext/5000c500fb1e99d3-p2 rw,relatime shared:5 - fuseblk /dev/sdb2 rw\n" +
		"106 1 0:60 / /volume1/@docker/overlay2/abc/merged rw,relatime shared:6 - overlay overlay rw\n"
	// What the container sees with individual read-only bind mounts.
	containerData := "200 100 0:50 / /host/ext rw,relatime shared:1 - overlay overlay rw\n" +
		"201 200 253:3 / /host/volumes/volume1 ro,relatime shared:2 - btrfs /dev/mapper/ug_pool1-volume1 ro\n" +
		"202 200 253:4 / /host/volumes/volume2 ro,relatime shared:3 - btrfs /dev/mapper/ug_pool2-volume1 ro\n" +
		"203 200 253:5 / /host/volumes/volume3 ro,relatime shared:4 - btrfs /dev/mapper/ug_pool3-volume1 ro\n" +
		"204 200 253:4 /@home /host/volumes/home ro,relatime shared:3 - btrfs /dev/mapper/ug_pool2-volume1 ro\n" +
		"205 200 8:18 / /host/ext/5000c500fb1e99d3-p2 ro,relatime shared:5 - fuseblk /dev/sdb2 ro\n" +
		"206 200 0:60 / /host/volumes/volume1/@docker/overlay2/abc/merged ro,relatime shared:6 - overlay overlay ro\n" +
		"207 200 0:50 / /host/volumes/volume4 ro,relatime shared:1 - overlay overlay ro\n"

	dir := t.TempDir()
	hostFile := filepath.Join(dir, "host_mountinfo")
	containerFile := filepath.Join(dir, "container_mountinfo")
	if err := os.WriteFile(hostFile, []byte(hostData), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(containerFile, []byte(containerData), 0600); err != nil {
		t.Fatal(err)
	}
	hostMounts, err := readMounts(hostFile)
	if err != nil {
		t.Fatal(err)
	}
	containerMounts, err := readMounts(containerFile)
	if err != nil {
		t.Fatal(err)
	}
	paths := resolveDiskPaths(defaultDiskPaths, verifyHostMounts(containerMounts, hostMounts))
	want := []string{
		"/host/volumes/volume1",
		"/host/volumes/volume2",
		"/host/volumes/volume3",
		"/host/ext/5000c500fb1e99d3-p2",
		"", "",
	}
	for i := range want {
		if paths[i] != want[i] {
			t.Fatalf("slot %d: got %q, want %q (all: %v)", i, paths[i], want[i], paths)
		}
	}
}

func TestOrdinaryDirectoryIsOffline(t *testing.T) {
	// An existing directory must not inherit the capacity of its parent FS.
	paths := []string{t.TempDir()}
	for _, procRoot := range []string{"/proc", t.TempDir()} {
		disks := readDisks(paths, procRoot)
		if len(disks) != 6 || disks[0].Online || disks[0].UsedPct != nil || disks[0].TotalBytes != 0 {
			t.Fatalf("ordinary directory reported as a disk: %+v", disks)
		}
	}
}

func TestAllAutomaticVolumes(t *testing.T) {
	mounts := []diskMount{
		{path: "/host/root/volume2", device: "8:2", fsType: "btrfs"},
		{path: "/host/root/volume1", device: "8:1", fsType: "btrfs"},
		{path: "/host/root/home", device: "8:1", fsType: "btrfs"},
		{path: "/host/root/volume1/@docker/merged", device: "0:3", fsType: "overlay"},
		{path: "/host/root/mnt/@ext/replacement", device: "8:3", fsType: "fuseblk"},
		{path: "/host/root/mnt/factory", device: "8:4", fsType: "ext4"},
	}
	paths := resolveDiskPaths([]string{"auto:/host/root/volume[0-9]*", "auto:/host/root/mnt/@ext"}, mounts)
	if paths[0] != "/host/root/volume1" || paths[1] != "/host/root/volume2" || paths[2] != "/host/root/mnt/@ext/replacement" || paths[3] != "" {
		t.Fatal(paths)
	}
}
