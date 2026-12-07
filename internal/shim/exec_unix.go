//go:build !windows

package shim

import "syscall"

func execBinary(binary string, args []string, env []string) (int, error) {
	argv := make([]string, 0, len(args)+1)
	argv = append(argv, binary)
	argv = append(argv, args...)

	if err := syscall.Exec(binary, argv, env); err != nil {
		return 1, err
	}
	return 0, nil
}
