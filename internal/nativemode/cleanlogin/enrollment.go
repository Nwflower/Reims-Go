package cleanlogin

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/nativemode/journal"
)

// DefaultEntryName is the per-user HKCU RunOnce entry name used for zero-password
// Clean Login relogon launch.
const DefaultEntryName = "ReimsNativeCleanLogin"

var (
	// ErrSignOutConfirmationRequired guards against accidental sign-out without
	// explicit user approval.
	ErrSignOutConfirmationRequired = errors.New("explicit user confirmation is required before triggering Windows sign-out for Clean Login")
	// ErrInvalidLauncherPath indicates the one-shot launcher command is missing or unverified.
	ErrInvalidLauncherPath = errors.New("valid absolute launcher executable path is required for Clean Login enrollment")
	// ErrReservedArgOverride indicates ExtraArgs attempted to override reserved
	// consume-oneshot flags or contained forbidden control characters (P1-4).
	ErrReservedArgOverride = errors.New("ExtraArgs must not override reserved flags (--data-root, --token, --entry-name) or contain control characters")
)

// QuoteWindowsArg quotes a single argument according to Microsoft
// CommandLineToArgvW / CRT parsing rules (doubling backslashes preceding quotes
// or trailing quotes) rather than Go string literals (P1-4).
func QuoteWindowsArg(arg string) string {
	if arg == "" {
		return `""`
	}
	needsQuote := false
	for i := 0; i < len(arg); i++ {
		switch arg[i] {
		case ' ', '\t', '"':
			needsQuote = true
		}
	}
	if !needsQuote {
		return arg
	}
	var b strings.Builder
	b.WriteByte('"')
	bs := 0
	for i := 0; i < len(arg); i++ {
		switch arg[i] {
		case '\\':
			bs++
		case '"':
			for j := 0; j < bs*2+1; j++ {
				b.WriteByte('\\')
			}
			b.WriteByte('"')
			bs = 0
		default:
			for j := 0; j < bs; j++ {
				b.WriteByte('\\')
			}
			b.WriteByte(arg[i])
			bs = 0
		}
	}
	for j := 0; j < bs*2; j++ {
		b.WriteByte('\\')
	}
	b.WriteByte('"')
	return b.String()
}

func hasASCIIControl(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

func validateCleanLoginArgs(entryName string, extra []string) error {
	if hasASCIIControl(entryName) {
		return fmt.Errorf("%w: entryName contains ASCII control characters", ErrReservedArgOverride)
	}
	for _, a := range extra {
		if hasASCIIControl(a) {
			return fmt.Errorf("%w: argument %q contains ASCII control characters", ErrReservedArgOverride, a)
		}
		norm := strings.ToLower(strings.TrimLeft(strings.TrimSpace(a), "-"))
		for _, reserved := range []string{"data-root", "token", "entry-name"} {
			if norm == reserved || strings.HasPrefix(norm, reserved+"=") {
				return fmt.Errorf("%w: %q", ErrReservedArgOverride, a)
			}
		}
	}
	return nil
}

// EnrollmentBackend abstracts the OS-specific per-user one-shot startup
// registration (HKCU RunOnce / Scheduled Task — NEVER Winlogon Shell/Userinit
// T1547.004 and NEVER plaintext AutoAdminLogon credentials!) and sign-out call.
type EnrollmentBackend interface {
	RegisterOneShotStartup(entryName, commandLine string) error
	DeleteOneShotStartup(entryName string) error
	TriggerUserSignOut(ctx context.Context) error
}

// EnrollmentRequest configures one zero-password Clean Login sign-out/relogon
// enrollment per docs/specs/native-mode-windows-v1.md §5.
type EnrollmentRequest struct {
	DataRoot              string
	EntryName             string
	AgentExe              string
	ExtraArgs             []string
	TokenTTL              time.Duration
	ExplicitUserConfirmed bool
	TriggerSignOut        bool
}

// EnrollmentOrchestrator coordinates the 5-state WAL lifecycle for Clean Login
// one-shot enrollment:
//  1. Pre-generate TokenID and persist WALIntentPending + EntryName in SessionJournal
//     BEFORE writing any token file or OS startup entry (P1-2, P1-5).
//  2. Advance WALIntentPending -> WALMutating and persist BEFORE touching token/OS startup.
//  3. Issue SID/Session/BootGen/TTL-bound OneShotTokenRecord and register per-user RunOnce
//     with exact Windows CommandLineToArgvW quoting (P1-4).
//  4. Advance WALMutating -> WALCommitted and persist BEFORE triggering sign-out.
//  5. On relogon, DeleteOneShotStartup MUST succeed BEFORE atomically consuming the token
//     so delete failure never orphans RunOnce without a recoverable token (P1-3).
type EnrollmentOrchestrator struct {
	Store      *journal.Store
	TokenStore *OneShotStore
	Backend    EnrollmentBackend
}

// Enroll executes the WAL-guarded one-shot Clean Login enrollment.
func (o *EnrollmentOrchestrator) Enroll(ctx context.Context, j *journal.SessionJournal, req EnrollmentRequest) (OneShotTokenRecord, error) {
	if o == nil || o.Store == nil || o.TokenStore == nil || o.Backend == nil || j == nil {
		return OneShotTokenRecord{}, errors.New("EnrollmentOrchestrator requires Store, TokenStore, Backend, and Journal")
	}
	if !req.ExplicitUserConfirmed {
		return OneShotTokenRecord{}, ErrSignOutConfirmationRequired
	}
	entryName := strings.TrimSpace(req.EntryName)
	if entryName == "" {
		entryName = DefaultEntryName
	}
	agentExe := strings.TrimSpace(req.AgentExe)
	if agentExe == "" || !filepath.IsAbs(agentExe) || hasASCIIControl(agentExe) {
		return OneShotTokenRecord{}, ErrInvalidLauncherPath
	}
	// Both binaries consume the same token and revoke the original entry name.
	switch strings.ToLower(filepath.Base(agentExe)) {
	case "reims-host.exe", "reims-host", "reims-native-agent.exe", "reims-native-agent":
	default:
		return OneShotTokenRecord{}, ErrInvalidLauncherPath
	}
	dataRoot := strings.TrimSpace(req.DataRoot)
	if dataRoot == "" {
		dataRoot = o.TokenStore.DataRoot
	}
	if strings.TrimSpace(dataRoot) == "" || hasASCIIControl(dataRoot) {
		return OneShotTokenRecord{}, errors.New("Clean Login enrollment requires valid non-empty DataRoot")
	}
	if err := validateCleanLoginArgs(entryName, req.ExtraArgs); err != nil {
		return OneShotTokenRecord{}, err
	}

	// Step 1: Pre-generate tokenID and persist WALIntentPending + EntryName
	// BEFORE writing oneshot-token.json or HKCU RunOnce (P1-2, P1-5).
	tokenID, err := NewTokenID()
	if err != nil {
		return OneShotTokenRecord{}, err
	}
	rollbackWAL := func() error {
		var rbErrs []error
		if j.HostMutations.OneShotPhase == journal.WALMutating || j.HostMutations.OneShotPhase == journal.WALCommitted {
			if tErr := j.TransitionOneShotPhase(journal.WALRestorePending); tErr != nil {
				return tErr
			}
			if sErr := o.Store.Save(j); sErr != nil {
				return fmt.Errorf("persist one-shot restore_pending: %w", sErr)
			}
		}
		delErr := o.Backend.DeleteOneShotStartup(entryName)
		revErr := o.TokenStore.Revoke(tokenID, true)
		if err := errors.Join(delErr, revErr); err != nil {
			return err
		}
		if tErr := j.TransitionOneShotPhase(journal.WALRestored); tErr != nil {
			rbErrs = append(rbErrs, tErr)
		} else if sErr := o.Store.Save(j); sErr != nil {
			rbErrs = append(rbErrs, fmt.Errorf("persist one-shot restored: %w", sErr))
		}
		return errors.Join(rbErrs...)
	}

	j.HostMutations.OneShotTokenID = tokenID
	j.HostMutations.OneShotEntryName = entryName
	j.HostMutations.OneShotPhase = journal.WALIntentPending
	if err := o.Store.Save(j); err != nil {
		return OneShotTokenRecord{}, fmt.Errorf("persist one-shot intent_pending: %w", err)
	}

	// Step 2: Advance WAL to mutating BEFORE creating token file or OS startup entry.
	if err := j.TransitionOneShotPhase(journal.WALMutating); err != nil {
		return OneShotTokenRecord{}, err
	}
	if err := o.Store.Save(j); err != nil {
		return OneShotTokenRecord{}, fmt.Errorf("persist one-shot mutating: %w", err)
	}

	rec, err := o.TokenStore.IssueWithID(tokenID, req.TokenTTL)
	if err != nil {
		rbErr := rollbackWAL()
		return OneShotTokenRecord{}, errors.Join(err, rbErr)
	}

	cmdParts := make([]string, 0, len(req.ExtraArgs)+8)
	cmdParts = append(cmdParts,
		QuoteWindowsArg(agentExe),
		"consume-oneshot",
		"--data-root", QuoteWindowsArg(dataRoot),
		"--token", QuoteWindowsArg(rec.TokenID),
		"--entry-name", QuoteWindowsArg(entryName),
	)
	for _, a := range req.ExtraArgs {
		cmdParts = append(cmdParts, QuoteWindowsArg(a))
	}
	if err := o.Backend.RegisterOneShotStartup(entryName, strings.Join(cmdParts, " ")); err != nil {
		rbErr := rollbackWAL()
		return OneShotTokenRecord{}, errors.Join(fmt.Errorf("register one-shot startup: %w", err), rbErr)
	}

	// Step 3: Commit WAL BEFORE triggering optional user sign-out.
	if err := j.TransitionOneShotPhase(journal.WALCommitted); err != nil {
		rbErr := rollbackWAL()
		return OneShotTokenRecord{}, errors.Join(err, rbErr)
	}
	if err := o.Store.Save(j); err != nil {
		rbErr := rollbackWAL()
		return OneShotTokenRecord{}, errors.Join(fmt.Errorf("persist one-shot committed: %w", err), rbErr)
	}

	if req.TriggerSignOut {
		if err := o.Backend.TriggerUserSignOut(ctx); err != nil {
			rbErr := rollbackWAL()
			return OneShotTokenRecord{}, errors.Join(fmt.Errorf("trigger user sign-out: %w", err), rbErr)
		}
	}
	return rec, nil
}

// ConsumeOnRelogon MUST be executed as the very first line on relogon: confirms
// OS startup entry deletion FIRST before irreversibly consuming the one-shot
// token so a transient deletion error never strands RunOnce without a token (P1-3).
// When Store is non-nil and a matching journal exists on disk, its OneShotPhase
// is transitioned through WALRestorePending -> WALRestored so subsequent
// admission/recovery sees a cleanly closed WAL (P1-5).
func (o *EnrollmentOrchestrator) ConsumeOnRelogon(entryName, tokenID string) (OneShotTokenRecord, error) {
	if o == nil || o.TokenStore == nil || o.Backend == nil {
		return OneShotTokenRecord{}, errors.New("EnrollmentOrchestrator requires TokenStore and Backend")
	}
	if strings.TrimSpace(entryName) == "" {
		entryName = DefaultEntryName
	}
	var matchedJournal *journal.SessionJournal
	if o.Store != nil {
		j, exists, err := o.Store.Load()
		if err != nil {
			return OneShotTokenRecord{}, fmt.Errorf("load session journal before consuming one-shot token: %w", err)
		}
		if exists {
			if j.HostMutations.OneShotPhase == journal.WALRestored {
				return OneShotTokenRecord{}, fmt.Errorf("%w: already consumed", ErrTokenMismatch)
			}
			storedTok := strings.TrimSpace(j.HostMutations.OneShotTokenID)
			if storedTok == "" || storedTok != strings.TrimSpace(tokenID) {
				return OneShotTokenRecord{}, fmt.Errorf("%w: journal has %q, consume requested %q", ErrTokenMismatch, storedTok, tokenID)
			}
			storedEntry := strings.TrimSpace(j.HostMutations.OneShotEntryName)
			if storedEntry == "" || storedEntry != entryName {
				return OneShotTokenRecord{}, fmt.Errorf("one-shot entry name mismatch: journal has %q, consume requested %q", storedEntry, entryName)
			}
			if j.HostMutations.OneShotPhase == journal.WALMutating || j.HostMutations.OneShotPhase == journal.WALCommitted {
				if err := j.TransitionOneShotPhase(journal.WALRestorePending); err != nil {
					return OneShotTokenRecord{}, err
				}
				if err := o.Store.Save(j); err != nil {
					return OneShotTokenRecord{}, fmt.Errorf("persist one-shot restore_pending on consume: %w", err)
				}
			}
			matchedJournal = j
		}
	}
	if err := o.Backend.DeleteOneShotStartup(entryName); err != nil {
		return OneShotTokenRecord{}, fmt.Errorf("delete one-shot startup %q before consuming token: %w", entryName, err)
	}
	rec, err := o.TokenStore.Consume(tokenID)
	if err != nil {
		return OneShotTokenRecord{}, err
	}
	if matchedJournal != nil && matchedJournal.HostMutations.OneShotPhase != journal.WALRestored {
		if tErr := matchedJournal.TransitionOneShotPhase(journal.WALRestored); tErr != nil {
			return rec, tErr
		}
		if sErr := o.Store.Save(matchedJournal); sErr != nil {
			return rec, fmt.Errorf("persist one-shot restored on consume: %w", sErr)
		}
	}
	return rec, nil
}
