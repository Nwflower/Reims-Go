package cleanlogin

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/nativemode/journal"
)

type fakeEnrollmentBackend struct {
	registered map[string]string
	regErr     error
	delErr     error
	signOutErr error
	signOuts   int
	deletes    int
}

func (b *fakeEnrollmentBackend) RegisterOneShotStartup(entryName, cmdLine string) error {
	if b.regErr != nil {
		return b.regErr
	}
	if b.registered == nil {
		b.registered = make(map[string]string)
	}
	b.registered[entryName] = cmdLine
	return nil
}

func (b *fakeEnrollmentBackend) DeleteOneShotStartup(entryName string) error {
	b.deletes++
	if b.delErr != nil {
		return b.delErr
	}
	delete(b.registered, entryName)
	return nil
}

func (b *fakeEnrollmentBackend) TriggerUserSignOut(context.Context) error {
	b.signOuts++
	return b.signOutErr
}

func TestBothHostNamesConsumeAndRevoke(t *testing.T) {
	for _, name := range []string{"reims-host.exe", "reims-native-agent.exe"} {
		root := t.TempDir()
		b := &fakeEnrollmentBackend{}
		o := EnrollmentOrchestrator{Store: journal.NewStore(root), TokenStore: &OneShotStore{DataRoot: root}, Backend: b}
		j := journal.NewSessionJournal("")
		path := filepath.Join(root, "Program Files", name)
		rec, err := o.Enroll(t.Context(), &j, EnrollmentRequest{AgentExe: path, ExplicitUserConfirmed: true, TokenTTL: time.Minute})
		if err != nil || !strings.HasPrefix(b.registered[DefaultEntryName], QuoteWindowsArg(path)+" consume-oneshot ") {
			t.Fatalf("register %s: %v", name, err)
		}
		if _, err := o.ConsumeOnRelogon("", rec.TokenID); err != nil || len(b.registered) != 0 {
			t.Fatalf("consume %s: %v", name, err)
		}
	}
}

func TestEnrollmentOrchestratorWALRollbackAndSingleUseRelogon(t *testing.T) {
	root := t.TempDir()
	jStore := journal.NewStore(root)
	tStore := &OneShotStore{DataRoot: root}
	backend := &fakeEnrollmentBackend{}
	orch := &EnrollmentOrchestrator{Store: jStore, TokenStore: tStore, Backend: backend}

	agentExe := filepath.Join(root, "reims-native-agent.exe")

	// 1. Missing ExplicitUserConfirmed MUST fail closed before creating any token/entry.
	j := journal.NewSessionJournal("nm-cl-unconfirmed")
	if _, err := orch.Enroll(context.Background(), &j, EnrollmentRequest{
		DataRoot: root,
		AgentExe: agentExe,
	}); !errors.Is(err, ErrSignOutConfirmationRequired) {
		t.Fatalf("Enroll(unconfirmed) = %v, want ErrSignOutConfirmationRequired", err)
	}
	// Relative path MUST fail closed.
	if _, err := orch.Enroll(context.Background(), &j, EnrollmentRequest{
		DataRoot:              root,
		AgentExe:              "relative-agent.exe",
		ExplicitUserConfirmed: true,
	}); !errors.Is(err, ErrInvalidLauncherPath) {
		t.Fatalf("Enroll(relative path) = %v, want ErrInvalidLauncherPath", err)
	}

	// 2. Sign-out failure MUST delete startup entry, revoke token, and advance WAL to restored!
	backend.signOutErr = errors.New("user canceled sign-out")
	jFail := journal.NewSessionJournal("nm-cl-signout-fail")
	if _, err := orch.Enroll(context.Background(), &jFail, EnrollmentRequest{
		DataRoot:              root,
		AgentExe:              agentExe,
		ExplicitUserConfirmed: true,
		TriggerSignOut:        true,
	}); err == nil {
		t.Fatal("expected sign-out failure error")
	}
	if len(backend.registered) != 0 {
		t.Fatalf("startup entry leaked after sign-out failure: %+v", backend.registered)
	}
	if _, err := os.Stat(tStore.Path()); !os.IsNotExist(err) {
		t.Fatalf("token file leaked after sign-out failure: %v", err)
	}
	if jFail.HostMutations.OneShotPhase != journal.WALRestored {
		t.Fatalf("OneShotPhase after rollback = %q, want restored", jFail.HostMutations.OneShotPhase)
	}

	// 3. Clean enrollment -> ConsumeOnRelogon deletes startup entry FIRST and atomically consumes token!
	backend.signOutErr = nil
	jOK := journal.NewSessionJournal("nm-cl-ok")
	rec, err := orch.Enroll(context.Background(), &jOK, EnrollmentRequest{
		DataRoot:              root,
		AgentExe:              agentExe,
		TokenTTL:              10 * time.Minute,
		ExplicitUserConfirmed: true,
		TriggerSignOut:        true,
	})
	if err != nil {
		t.Fatalf("Enroll(clean): %v", err)
	}
	if jOK.HostMutations.OneShotPhase != journal.WALCommitted || len(backend.registered) != 1 || backend.signOuts != 2 {
		t.Fatalf("unexpected post-enroll state: phase=%q reg=%d signOuts=%d", jOK.HostMutations.OneShotPhase, len(backend.registered), backend.signOuts)
	}

	got, err := orch.ConsumeOnRelogon("", rec.TokenID)
	if err != nil || got.TokenID != rec.TokenID {
		t.Fatalf("ConsumeOnRelogon = (%+v, %v)", got, err)
	}
	if len(backend.registered) != 0 {
		t.Fatalf("ConsumeOnRelogon left startup entry behind: %+v", backend.registered)
	}
	// Replay MUST fail closed!
	backend.deletes = 0
	if _, err := orch.ConsumeOnRelogon("", rec.TokenID); err == nil {
		t.Fatal("replayed ConsumeOnRelogon must fail")
	}
	if backend.deletes != 0 {
		t.Fatal("replay attempted deletion")
	}
}

func TestEnrollmentQuotingReservedArgsCustomEntryAndDeleteFailurePreservesToken(t *testing.T) {
	// P1-4: Windows CommandLineToArgvW quoting rules.
	if got := QuoteWindowsArg(`C:\Program Files\Reims\`); got != `"C:\Program Files\Reims\\"` {
		t.Fatalf("QuoteWindowsArg(trailing backslash) = %s", got)
	}
	if got := QuoteWindowsArg(`val"with\quote`); got != `"val\"with\quote"` {
		t.Fatalf("QuoteWindowsArg(quote) = %s", got)
	}

	root := t.TempDir()
	jStore := journal.NewStore(root)
	tStore := &OneShotStore{DataRoot: root}
	backend := &fakeEnrollmentBackend{}
	orch := &EnrollmentOrchestrator{Store: jStore, TokenStore: tStore, Backend: backend}
	agentExe := filepath.Join(root, "Program Files", "reims-native-agent.exe")

	// P1-4: Reserved flag injection & ASCII control chars in ExtraArgs MUST fail closed!
	for _, bad := range [][]string{{"--token", "evil"}, {"--data-root=/tmp"}, {"-entry-name=x"}, {"foo\nbar"}, {"foo\x07bar"}, {"foo\x1b[31m"}} {
		jBad := journal.NewSessionJournal("nm-cl-bad-args")
		if _, err := orch.Enroll(context.Background(), &jBad, EnrollmentRequest{
			DataRoot:              root,
			AgentExe:              agentExe,
			ExtraArgs:             bad,
			ExplicitUserConfirmed: true,
		}); !errors.Is(err, ErrReservedArgOverride) {
			t.Fatalf("Enroll(bad ExtraArgs=%v) = %v, want ErrReservedArgOverride", bad, err)
		}
	}

	// P1-5: Registration failure after WALMutating MUST cleanly close WAL to WALRestored!
	backend.regErr = errors.New("registry write denied")
	jRegFail := journal.NewSessionJournal("nm-cl-reg-fail")
	if _, err := orch.Enroll(context.Background(), &jRegFail, EnrollmentRequest{
		DataRoot:              root,
		EntryName:             "RegFailEntry",
		AgentExe:              agentExe,
		ExplicitUserConfirmed: true,
	}); err == nil {
		t.Fatal("expected register failure")
	}
	if jRegFail.HostMutations.OneShotPhase != journal.WALRestored {
		t.Fatalf("OneShotPhase after register failure rollback = %q, want restored", jRegFail.HostMutations.OneShotPhase)
	}
	backend.regErr = nil

	// P1-2 & P1-5: Custom EntryName persisted in WAL; WAL persisted BEFORE token file creation;
	// P1-3: DeleteOneShotStartup failure MUST NOT consume token so retry succeeds AND closes WAL!
	jCustom := journal.NewSessionJournal("nm-cl-custom")
	rec, err := orch.Enroll(context.Background(), &jCustom, EnrollmentRequest{
		DataRoot:              root,
		EntryName:             "CustomReimsEntry",
		AgentExe:              agentExe,
		ExtraArgs:             []string{"--vm-name", "my macOS vm"},
		ExplicitUserConfirmed: true,
	})
	if err != nil {
		t.Fatalf("Enroll(custom): %v", err)
	}
	if jCustom.HostMutations.OneShotEntryName != "CustomReimsEntry" {
		t.Fatalf("OneShotEntryName = %q, want CustomReimsEntry", jCustom.HostMutations.OneShotEntryName)
	}
	cmd := backend.registered["CustomReimsEntry"]
	if !strings.Contains(cmd, `"my macOS vm"`) || !strings.Contains(cmd, QuoteWindowsArg(agentExe)) {
		t.Fatalf("unexpected Windows-quoted RunOnce cmdline: %s", cmd)
	}

	// Mismatched entry name or mismatched token ID against persisted journal MUST fail closed
	// WITHOUT deleting startup entry or consuming token!
	if _, err := orch.ConsumeOnRelogon("WrongEntryName", rec.TokenID); err == nil {
		t.Fatal("expected entry name mismatch failure")
	}
	if _, err := orch.ConsumeOnRelogon("CustomReimsEntry", "0000000000000000000000000000000000000000000000000000000000000000"); !errors.Is(err, ErrTokenMismatch) {
		t.Fatalf("mismatched token consume = %v, want ErrTokenMismatch", err)
	}
	if len(backend.registered) != 1 {
		t.Fatalf("mismatched ConsumeOnRelogon deleted startup entry: %+v", backend.registered)
	}
	if _, err := os.Stat(tStore.Path()); err != nil {
		t.Fatalf("mismatched ConsumeOnRelogon deleted token file: %v", err)
	}

	// Delete failure must fail closed and preserve token file for retry!
	backend.delErr = errors.New("registry transient error")
	if _, err := orch.ConsumeOnRelogon("CustomReimsEntry", rec.TokenID); err == nil {
		t.Fatal("expected error when DeleteOneShotStartup fails")
	}
	if _, err := os.Stat(tStore.Path()); err != nil {
		t.Fatalf("token file was prematurely deleted on RunOnce delete failure: %v", err)
	}
	// Retry after registry recovers MUST succeed, delete both entry & token, and close WAL to restored!
	backend.delErr = nil
	got, err := orch.ConsumeOnRelogon("CustomReimsEntry", rec.TokenID)
	if err != nil || got.TokenID != rec.TokenID {
		t.Fatalf("retry ConsumeOnRelogon = (%+v, %v)", got, err)
	}
	if len(backend.registered) != 0 {
		t.Fatalf("CustomReimsEntry still present: %+v", backend.registered)
	}
	loaded, exists, err := jStore.Load()
	if err != nil || !exists || loaded.HostMutations.OneShotPhase != journal.WALRestored {
		t.Fatalf("journal after ConsumeOnRelogon = (%q, exists=%v, %v), want restored", loaded.HostMutations.OneShotPhase, exists, err)
	}

	// Empty TokenID, empty EntryName, corrupt journal, and wrong-token Consume MUST fail closed
	// WITHOUT deleting startup entry or token file!
	rootStrict := t.TempDir()
	jsStrict := journal.NewStore(rootStrict)
	tsStrict := &OneShotStore{DataRoot: rootStrict}
	beStrict := &fakeEnrollmentBackend{registered: map[string]string{"StrictEntry": "cmd"}}
	orchStrict := &EnrollmentOrchestrator{Store: jsStrict, TokenStore: tsStrict, Backend: beStrict}
	recStrict, err := tsStrict.Issue(10 * time.Minute)
	if err != nil {
		t.Fatalf("Issue(strict): %v", err)
	}

	// 1. Empty OneShotTokenID in existing journal -> rejected, nothing deleted.
	jEmptyTok := journal.NewSessionJournal("nm-empty-tok")
	jEmptyTok.HostMutations.OneShotEntryName = "StrictEntry"
	jEmptyTok.HostMutations.OneShotPhase = journal.WALCommitted
	_ = jsStrict.Save(&jEmptyTok)
	if _, err := orchStrict.ConsumeOnRelogon("StrictEntry", recStrict.TokenID); !errors.Is(err, ErrTokenMismatch) {
		t.Fatalf("empty journal TokenID = %v, want ErrTokenMismatch", err)
	}
	// 2. Empty OneShotEntryName in existing journal -> rejected, nothing deleted.
	jEmptyEntry := journal.NewSessionJournal("nm-empty-entry")
	jEmptyEntry.HostMutations.OneShotTokenID = recStrict.TokenID
	jEmptyEntry.HostMutations.OneShotPhase = journal.WALCommitted
	_ = jsStrict.Save(&jEmptyEntry)
	if _, err := orchStrict.ConsumeOnRelogon("StrictEntry", recStrict.TokenID); err == nil {
		t.Fatal("empty journal EntryName must fail closed")
	}
	// 3. Corrupt journal JSON -> rejected, nothing deleted.
	_ = os.WriteFile(jsStrict.JournalPath(), []byte("{corrupt"), 0o600)
	if _, err := orchStrict.ConsumeOnRelogon("StrictEntry", recStrict.TokenID); err == nil {
		t.Fatal("corrupt journal must fail closed")
	}
	// 4. Wrong token ID passed directly to OneShotStore.Consume MUST preserve token file!
	if _, err := tsStrict.Consume("0000000000000000000000000000000000000000000000000000000000000000"); !errors.Is(err, ErrTokenMismatch) {
		t.Fatalf("wrong token Consume = %v, want ErrTokenMismatch", err)
	}
	if len(beStrict.registered) != 1 {
		t.Fatalf("strict failures deleted startup entry: %+v", beStrict.registered)
	}
	if _, err := os.Stat(tsStrict.Path()); err != nil {
		t.Fatalf("strict failures deleted token file: %v", err)
	}
}
