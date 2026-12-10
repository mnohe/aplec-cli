//go:build windows

package runner

import (
	"crypto/sha256"
	"fmt"
	"os/exec"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

var operationMachineID = sync.OnceValues(func() (string, error) {
	key, err := registry.OpenKey(registry.LOCAL_MACHINE, `SOFTWARE\Microsoft\Cryptography`, registry.QUERY_VALUE|registry.WOW64_64KEY)
	if err != nil {
		return "", fmt.Errorf("read Windows host identity: %w", err)
	}
	defer key.Close()
	value, _, err := key.GetStringValue("MachineGuid")
	if err != nil {
		return "", fmt.Errorf("read Windows host identity: %w", err)
	}
	if value == "" {
		return "", fmt.Errorf("Windows host identity is missing")
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(value))), nil
})

func operationJobName(id string) *uint16 {
	name, _ := windows.UTF16PtrFromString(`Global\aplec-resource-operation-` + id)
	return name
}

func prepareOperationJob(cmd *exec.Cmd, id string) (*processTree, error) {
	job, err := windows.CreateJobObject(nil, operationJobName(id))
	if err != nil {
		return nil, err
	}
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		windows.CloseHandle(job)
		return nil, err
	}
	// No command instructions may run outside the job, including if the
	// wrapper exits in the interval between process creation and assignment.
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_SUSPENDED, HideWindow: true}
	return &processTree{job: job}, nil
}
