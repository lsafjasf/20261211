package handover

import (
	"strconv"
	"strings"
)

func strconvAtoi(s string) (int, error) { return strconv.Atoi(s) }

func readPPID(pid int) int {
	data, err := readProcStat(pid)
	if err != nil {
		return -1
	}
	// stat: pid (comm) state ppid ... — the comm field may contain spaces,
	// so locate the final ')' before splitting fields.
	closeIdx := strings.LastIndexByte(data, ')')
	if closeIdx < 0 || closeIdx+2 >= len(data) {
		return -1
	}
	fields := strings.Fields(data[closeIdx+2:])
	if len(fields) < 2 {
		return -1
	}
	ppid, err := strconv.Atoi(fields[1])
	if err != nil {
		return -1
	}
	return ppid
}
