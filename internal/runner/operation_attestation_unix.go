//go:build !windows

package runner

import (
	"context"
	"fmt"
)

type operationAttestationDescriptor struct{}

func (b *operationBinding) hasOperationAttestation() (bool, error) { return false, nil }
func (b operationBinding) attestSession(context.Context) error     { return ErrOperationClaimLost }

// StartOperationAttestation requires the Windows host of a managed MXC invocation.
func StartOperationAttestation(context.Context, string) (func(), error) {
	return nil, fmt.Errorf("operation attestation requires a Windows MXC host")
}
