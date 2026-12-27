package netuplink

import (
	"errors"
	"strings"
	"testing"

	"github.com/Nwflower/reims-go/internal/i18n"
)

func TestRunNetworkTransactionBranches(t *testing.T) {
	errPrep := errors.New("prep failed")
	errCommit := errors.New("commit failed")
	errRbHost := errors.New("rollback host failed")
	errRbCfg := errors.New("rollback config failed")

	tests := []struct {
		name         string
		tx           Transaction
		wantRestored bool
		wantErrCode  string
		wantErrSub   string
	}{
		{
			name: "happy path",
			tx: Transaction{
				PrepareHost:    func() error { return nil },
				CommitConfig:   func() error { return nil },
				RollbackConfig: func() error { t.Fatal("unexpected rollbackConfig"); return nil },
				RollbackHost:   func() error { t.Fatal("unexpected rollbackHost"); return nil },
			},
		},
		{
			name: "prepare fails rollback host succeeds",
			tx: Transaction{
				PrepareHost:    func() error { return errPrep },
				CommitConfig:   func() error { t.Fatal("unexpected commitConfig"); return nil },
				RollbackConfig: func() error { t.Fatal("unexpected rollbackConfig"); return nil },
				RollbackHost:   func() error { return nil },
			},
			wantRestored: true,
			wantErrCode:  "E_NETWORK_SWITCH_UNCHANGED",
		},
		{
			name: "prepare fails rollback host fails",
			tx: Transaction{
				PrepareHost:    func() error { return errPrep },
				CommitConfig:   func() error { return nil },
				RollbackConfig: func() error { return nil },
				RollbackHost:   func() error { return errRbHost },
			},
			wantRestored: false,
			wantErrCode:  "E_NETWORK_HOST_ROLLBACK",
		},
		{
			name: "commit fails both rollbacks succeed",
			tx: Transaction{
				PrepareHost:    func() error { return nil },
				CommitConfig:   func() error { return errCommit },
				RollbackConfig: func() error { return nil },
				RollbackHost:   func() error { return nil },
			},
			wantRestored: true,
			wantErrCode:  "E_NETWORK_SWITCH_ROLLED_BACK",
		},
		{
			name: "commit fails rollback fails",
			tx: Transaction{
				PrepareHost:    func() error { return nil },
				CommitConfig:   func() error { return errCommit },
				RollbackConfig: func() error { return errRbCfg },
				RollbackHost:   func() error { return errRbHost },
			},
			wantRestored: false,
			wantErrSub:   "rollback config failed",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			restored, err := RunTransaction(tc.tx)
			if restored != tc.wantRestored {
				t.Fatalf("restored = %v, want %v (err=%v)", restored, tc.wantRestored, err)
			}
			if tc.wantErrCode == "" && tc.wantErrSub == "" {
				if err != nil {
					t.Fatalf("unexpected err: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatal("expected error, got nil")
			}
			if tc.wantErrCode != "" {
				var coded *i18n.CodedError
				if !errors.As(err, &coded) || coded.Code != tc.wantErrCode {
					t.Fatalf("err = %v, want code %s", err, tc.wantErrCode)
				}
			}
			if tc.wantErrSub != "" && !strings.Contains(err.Error(), tc.wantErrSub) {
				t.Fatalf("err = %q, want substring %q", err.Error(), tc.wantErrSub)
			}
		})
	}
}
