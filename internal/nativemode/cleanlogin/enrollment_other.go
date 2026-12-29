//go:build !windows

package cleanlogin

import (
	"context"
	"errors"
)

type stubEnrollmentBackend struct{}

// DefaultEnrollmentBackend returns a non-Windows stub backend.
func DefaultEnrollmentBackend() EnrollmentBackend {
	return stubEnrollmentBackend{}
}

func (stubEnrollmentBackend) RegisterOneShotStartup(_, _ string) error {
	return errors.New("Windows Clean Login one-shot enrollment is only supported on Windows")
}

func (stubEnrollmentBackend) DeleteOneShotStartup(_ string) error {
	return nil
}

func (stubEnrollmentBackend) TriggerUserSignOut(_ context.Context) error {
	return errors.New("Windows user sign-out is only supported on Windows")
}
