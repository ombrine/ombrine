//go:build !unix

package pipewire

func closeFd(fd int) {}
