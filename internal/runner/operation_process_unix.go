//go:build !windows

package runner

import (
	"fmt"
	"os/exec"
)

func operationMachineID() (string, error) {
	return "", fmt.Errorf("Windows operation ownership is unavailable")
}

func prepareOperationJob(*exec.Cmd, string) (*processTree, error) {
	return nil, fmt.Errorf("resource operations require Windows nested Job Objects")
}
