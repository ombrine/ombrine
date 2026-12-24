//go:build linux

package android

import (
	"os"
	"syscall"
	"testing"
)

// The media service's fds are checked before use: a Unix stream socket,
// and a memfd or ashmem region; anything else is closed and refused.
func TestMediaFDChecks(t *testing.T) {
	sp, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(sp[1])
	f, err := streamSocketFD(sp[0], "s")
	if err != nil {
		t.Fatalf("stream socket refused: %v", err)
	}
	f.Close()

	dg, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_DGRAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(dg[1])
	if _, err := streamSocketFD(dg[0], "d"); err == nil {
		t.Fatal("datagram socket accepted")
	}
	var st syscall.Stat_t
	if err := syscall.Fstat(dg[0], &st); err == nil {
		t.Fatal("refused fd not closed")
	}

	tmp, err := os.CreateTemp(t.TempDir(), "shm")
	if err != nil {
		t.Fatal(err)
	}
	if err := tmp.Truncate(1 << 20); err != nil {
		t.Fatal(err)
	}
	fd, err := syscall.Dup(int(tmp.Fd()))
	if err != nil {
		t.Fatal(err)
	}
	if f, err := shmFD(fd, "m", 1<<20); err != nil {
		t.Fatalf("regular file refused: %v", err)
	} else {
		f.Close()
	}
	fd, err = syscall.Dup(int(tmp.Fd()))
	tmp.Close()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := shmFD(fd, "m", 1<<20+1); err == nil {
		t.Fatal("short region accepted")
	}
	if !closed(fd) {
		t.Fatal("short region not closed")
	}
	if fd, err := syscall.Open("/dev/zero", syscall.O_RDWR, 0); err == nil {
		if _, err := shmFD(fd, "z", 4096); err == nil {
			t.Fatal("/dev/zero accepted as shared memory")
		}
		if !closed(fd) {
			t.Fatal("/dev/zero not closed")
		}
	}
	var p [2]int
	if err := syscall.Pipe(p[:]); err != nil {
		t.Fatal(err)
	}
	if _, err := shmFD(p[0], "p", 1); err == nil {
		t.Fatal("pipe accepted as shared memory")
	}
	if _, err := streamSocketFD(p[1], "p"); err == nil {
		t.Fatal("pipe accepted as a socket")
	}
}

// closed reports whether fd is no longer open.
func closed(fd int) bool {
	var st syscall.Stat_t
	return syscall.Fstat(fd, &st) != nil
}
