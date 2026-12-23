//go:build !(linux && (amd64 || arm64 || arm || loong64 || mips64 || mips64le || riscv64))

package x11

const haveSysV = false

func sysvCreate(int) (int, []byte, error) { return -1, nil, errNoShm }

func sysvRemove(int) {}

func sysvDetach([]byte) {}
