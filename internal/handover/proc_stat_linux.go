package handover

import (
	"fmt"
	"os"
)

func readProcStat(pid int) (string, error) {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return "", err
	}
	return string(data), nil
}
