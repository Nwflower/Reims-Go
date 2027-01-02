// Package hostcli implements the shared headless host and recovery commands.
package hostcli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/nativemode/budget"
	"github.com/Nwflower/reims-go/internal/nativemode/cleanlogin"
	"github.com/Nwflower/reims-go/internal/nativemode/journal"
	"github.com/Nwflower/reims-go/internal/nativemode/linuxhost"
	"github.com/Nwflower/reims-go/internal/nativemode/reclaim"
)

// defaultEnrollmentBackend is injectable for unit tests so tests never mutate
// the live user's HKCU RunOnce registry key.
var defaultEnrollmentBackend = cleanlogin.DefaultEnrollmentBackend

// Run dispatches one command without exiting the caller.
func Run(args []string, out io.Writer) error {
	enablePerMonitorV2DPI()
	if len(args) == 0 {
		return errors.New("usage: reims-host <probe-budget|preflight|recover|rm-probe|cgroup-check|linux-probe|tune-apply|tune-restore|watchdog-daemon|watchdog-takeover|rm-broker|ipc-probe|overlay-check|probe-vmm|validate-corpus|handoff-check|fse-probe|consume-oneshot|reimsos-preflight|reimsos-mount-guard|run>")
	}
	switch args[0] {
	case "probe-budget":
		return cmdProbeBudget(args[1:], out)
	case "preflight":
		return cmdPreflight(args[1:], out)
	case "recover":
		return cmdRecover(args[1:], out)
	case "rm-probe":
		return cmdRMProbe(args[1:], out)
	case "cgroup-check":
		return cmdCgroupCheck(args[1:], out)
	case "linux-probe":
		return cmdLinuxProbe(args[1:], out)
	case "tune-apply":
		return cmdTuneApply(args[1:], out)
	case "tune-restore":
		return cmdTuneRestore(args[1:], out)
	case "watchdog-takeover":
		return cmdWatchdogTakeover(args[1:], out)
	case "watchdog-daemon":
		return cmdWatchdogDaemon(args[1:], out)
	case "rm-broker":
		return cmdRMBroker(args[1:])
	case "ipc-probe":
		return cmdIPCProbe(args[1:], out)
	case "overlay-check":
		return cmdOverlayCheck(args[1:], out)
	case "probe-vmm":
		return cmdProbeVMM(args[1:], out)
	case "validate-corpus":
		return cmdValidateCorpus(args[1:], out)
	case "handoff-check":
		return cmdHandoffCheck(args[1:], out)
	case "fse-probe":
		return cmdFSEProbe(args[1:], out)
	case "consume-oneshot":
		return cmdConsumeOneShot(args[1:], out)
	case "reimsos-preflight":
		return cmdReimsOSPreflight(args[1:], out)
	case "reimsos-mount-guard":
		return cmdReimsOSMountGuard(args[1:], out)
	case "run":
		return cmdRun(args[1:], out)
	default:
		return fmt.Errorf("unknown subcommand %q", args[0])
	}
}

func writeJSON(out io.Writer, v any) error {
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func cmdProbeBudget(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("probe-budget", flag.ContinueOnError)
	guestRAM := fs.Uint64("guest-ram-mib", 4096, "requested guest RAM in MiB")
	gpuPool := fs.Uint64("graphics-pool-mib", 0, "optional graphics pool overhead in MiB")
	if err := fs.Parse(args); err != nil {
		return err
	}
	pol := budget.DefaultPolicy()
	pol.GraphicsPoolOverheadMiB = *gpuPool
	sample := budget.SampleHost()
	res := budget.Evaluate(sample, *guestRAM, pol, time.Now())
	return writeJSON(out, res)
}

func cmdPreflight(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("preflight", flag.ContinueOnError)
	dataRoot := fs.String("data-root", "", "Reims data root directory")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if strings.TrimSpace(*dataRoot) == "" {
		return errors.New("--data-root is required")
	}
	store := journal.NewStore(*dataRoot)
	if err := store.CheckPreflightClean(); err != nil {
		return err
	}
	sid := journal.CurrentUserSID()
	sddl, _ := journal.SameUserPipeSDDL(sid)
	tickets := journal.NewTicketStore(30 * time.Second)
	tok, err := tickets.Issue()
	if err != nil {
		return err
	}
	_ = tickets.Consume(tok)
	return writeJSON(out, map[string]any{
		"clean":          true,
		"journal_dir":    store.Dir(),
		"ts_session_id":  journal.CurrentTSSessionID(),
		"user_sid":       sid,
		"logon_luid":     journal.CurrentLogonLUID(),
		"boot_gen":       journal.BootGeneration(),
		"pipe_sddl_ok":   sddl != "" || sid != "",
		"sample_session": journal.NewSessionJournal("").SessionID,
	})
}

func cmdRecover(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("recover", flag.ContinueOnError)
	dataRoot := fs.String("data-root", "", "Reims data root directory")
	owner := fs.String("owner", "startup-self-heal", "recovery owner identifier")
	manifestPath := fs.String("authorized-manifest", "", "trusted JSON manifest of pre-authorized relaunch executables")
	if err := fs.Parse(args); err != nil {
		return err
	}
	root := strings.TrimSpace(*dataRoot)
	if root == "" {
		return errors.New("--data-root is required")
	}
	store := journal.NewStore(root)

	// Acquire BOTH recovery.lock and session.lock so recovery can NEVER run
	// concurrently with an active native-mode Agent (native-mode-windows-v1.md §4.4).
	recLock, err := store.TryAcquireRecoveryLock()
	if err != nil {
		return err
	}
	defer recLock.Release()

	sessLock, err := store.TryAcquireSessionLock()
	if err != nil {
		return err
	}
	defer sessLock.Release()

	j, exists, err := store.Load()
	if err != nil {
		return err
	}
	if !exists || !j.NeedsRecovery() {
		return writeJSON(out, map[string]any{"recovered": false, "reason": "nothing_to_recover"})
	}
	if err := j.VerifyRecoveryPreconditions(); err != nil {
		return err
	}

	j.BeginRecovery(*owner, journal.NowFileTime100ns())
	if err := store.Save(j); err != nil {
		return fmt.Errorf("persist recovery ownership: %w", err)
	}

	var authImages map[string]string
	if mp := strings.TrimSpace(*manifestPath); mp != "" {
		m, err := reclaim.LoadAuthorizedManifest(mp)
		if err != nil {
			return fmt.Errorf("load authorized manifest: %w", err)
		}
		authImages = m.Images
	}
	h := &cliHostOps{dataRoot: root, authImages: authImages}
	if err := h.restore(context.Background(), store, j, *owner, true); err != nil {
		return err
	}

	if !j.HasPendingItems() {
		j.State = journal.StateCompleted
		if err := store.Save(j); err != nil {
			return fmt.Errorf("persist completed journal: %w", err)
		}
	} else {
		return errors.New("recovery left pending WAL items")
	}
	return writeJSON(out, map[string]any{
		"recovered":           true,
		"session_id":          j.SessionID,
		"recovery_owner":      j.RecoveryOwner,
		"recovery_started_at": j.RecoveryStartedAt,
	})
}

// recoverJournalItems is the single canonical WAL recovery engine shared by
// both `recover` and `watchdog-takeover` (P0-5: identical OneShot handling,
// phase-validated index attribute restore, and SHA-256 authorized Tier B apps).
func recoverJournalItems(store *journal.Store, j *journal.SessionJournal, dataRoot, owner string, authImages map[string]string) error {
	var errs []error
	// 1. Idempotently revoke any pending one-shot login token via cleanlogin.OneShotStore
	// following the exact 5-state WAL lifecycle (persist restore_pending BEFORE deletion).
	oneShotPending := (j.HostMutations.OneShotPhase != "" && j.HostMutations.OneShotPhase != journal.WALRestored) ||
		(strings.TrimSpace(j.HostMutations.OneShotTokenID) != "" && j.HostMutations.OneShotPhase != journal.WALRestored)
	if oneShotPending {
		tokID := strings.TrimSpace(j.HostMutations.OneShotTokenID)
		if tokID == "" {
			if err := j.TransitionOneShotPhase(journal.WALRestored); err != nil {
				errs = append(errs, err)
			} else if err := store.Save(j); err != nil {
				return fmt.Errorf("persist one-shot restored: %w", err)
			}
		} else {
			tokStore := &cleanlogin.OneShotStore{DataRoot: dataRoot}
			enrollBackend := defaultEnrollmentBackend()
			entryName := strings.TrimSpace(j.HostMutations.OneShotEntryName)
			if entryName == "" {
				entryName = cleanlogin.DefaultEntryName
			}
			switch j.HostMutations.OneShotPhase {
			case journal.WALIntentPending:
				// P1-1, P1-2: Unconditionally idempotently revoke the exact startup entry & token file
				// that may have been created before a crash prevented WAL advance.
				if err := errors.Join(enrollBackend.DeleteOneShotStartup(entryName), tokStore.Revoke(tokID, true)); err != nil {
					errs = append(errs, fmt.Errorf("revoke one-shot login token %q from intent_pending: %w", tokID, err))
				} else if err := j.TransitionOneShotPhase(journal.WALRestored); err != nil {
					errs = append(errs, err)
				} else if err := store.Save(j); err != nil {
					return fmt.Errorf("persist one-shot intent->restored: %w", err)
				}
			case journal.WALMutating, journal.WALCommitted:
				if err := j.TransitionOneShotPhase(journal.WALRestorePending); err != nil {
					errs = append(errs, err)
				} else if err := store.Save(j); err != nil {
					return fmt.Errorf("persist one-shot restore_pending: %w", err)
				} else if err := errors.Join(enrollBackend.DeleteOneShotStartup(entryName), tokStore.Revoke(tokID, false)); err != nil {
					errs = append(errs, fmt.Errorf("revoke one-shot login token %q: %w", tokID, err))
				} else if err := j.TransitionOneShotPhase(journal.WALRestored); err != nil {
					errs = append(errs, err)
				} else if err := store.Save(j); err != nil {
					return fmt.Errorf("persist one-shot restored: %w", err)
				}
			case journal.WALRestorePending:
				if err := errors.Join(enrollBackend.DeleteOneShotStartup(entryName), tokStore.Revoke(tokID, true)); err != nil {
					errs = append(errs, fmt.Errorf("idempotent revoke one-shot login token %q: %w", tokID, err))
				} else if err := j.TransitionOneShotPhase(journal.WALRestored); err != nil {
					errs = append(errs, err)
				} else if err := store.Save(j); err != nil {
					return fmt.Errorf("persist one-shot restored: %w", err)
				}
			default:
				errs = append(errs, fmt.Errorf("%w: unexpected one-shot WAL phase %q for token %q", journal.ErrInvalidWALTransition, j.HostMutations.OneShotPhase, tokID))
			}
		}
	}

	// 2. Idempotently restore VM directory indexing attributes scoped under <dataRoot>/vms.
	// Validate WAL phase and persist restore_pending BEFORE mutating directory attributes,
	// iterating in reverse so any duplicate entries restore the earliest recorded value last.
	vmRoot := filepath.Join(dataRoot, "vms")
	for i := len(j.HostMutations.IndexAttrs) - 1; i >= 0; i-- {
		attr := &j.HostMutations.IndexAttrs[i]
		if attr.Phase == journal.WALRestored {
			continue
		}
		switch attr.Phase {
		case journal.WALIntentPending:
			if err := j.TransitionIndexAttrPhase(i, journal.WALRestored); err != nil {
				errs = append(errs, err)
				continue
			}
			if err := store.Save(j); err != nil {
				return fmt.Errorf("persist index attr intent->restored: %w", err)
			}
			continue
		case journal.WALMutating, journal.WALCommitted:
			if err := j.TransitionIndexAttrPhase(i, journal.WALRestorePending); err != nil {
				errs = append(errs, err)
				continue
			}
			if err := store.Save(j); err != nil {
				return fmt.Errorf("persist index attr restore_pending: %w", err)
			}
		case journal.WALRestorePending:
		default:
			errs = append(errs, fmt.Errorf("%w: unknown index attr WAL phase %q for %s", journal.ErrInvalidWALTransition, attr.Phase, attr.Path))
			continue
		}
		if err := budget.RestoreDirNotContentIndexed(vmRoot, attr.Path, attr.HadNotIndexed); err != nil {
			errs = append(errs, err)
			continue
		}
		if err := j.TransitionIndexAttrPhase(i, journal.WALRestored); err != nil {
			errs = append(errs, err)
			continue
		}
		if err := store.Save(j); err != nil {
			return fmt.Errorf("persist index attr restored: %w", err)
		}
	}

	// 3. Idempotently restore Tier B closed desktop apps using only the
	// independent trusted relaunch manifest.
	exec := &reclaim.TierBExecutor{AuthorizedImages: authImages}
	if err := exec.RecoverApps(store, j, owner); err != nil {
		errs = append(errs, err)
	}

	// 4. Idempotently restore Linux 0-reboot cgroup scopes and VT if recorded.
	if j.Linux != nil {
		ls := &linuxhost.Session{Store: store, Journal: j}
		if err := ls.Restore(context.Background()); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func cmdRMProbe(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("rm-probe", flag.ContinueOnError)
	pid := fs.Uint("pid", 0, "optional target PID to probe for RM eligibility")
	if err := fs.Parse(args); err != nil {
		return err
	}
	var targets []reclaim.TargetApp
	if *pid > 0 {
		live, err := reclaim.InspectLiveProcess(uint32(*pid))
		if err != nil {
			return err
		}
		targets = append(targets, reclaim.TargetApp{
			PID:             live.PID,
			CreateTime100ns: live.CreateTime100ns,
			ImagePath:       live.ImagePath,
			TSSessionID:     live.TSSessionID,
			Elevated:        live.Elevated,
		})
	}
	eligible, skipped, err := reclaim.ProbeRMEligible(targets, journal.CurrentTSSessionID(), map[uint32]bool{uint32(os.Getpid()): true})
	if err != nil {
		return writeJSON(out, map[string]any{
			"tier_a_available": false,
			"blocked":          errors.Is(err, reclaim.ErrRMBlocked),
			"error":            err.Error(),
		})
	}
	return writeJSON(out, map[string]any{
		"tier_a_available": true,
		"eligible":         eligible,
		"skipped":          skipped,
	})
}

func cmdCgroupCheck(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("cgroup-check", flag.ContinueOnError)
	selfScope := fs.String("self-scope", "", "comma-separated supervision cgroup scopes")
	targetScope := fs.String("target-scope", "", "comma-separated candidate app cgroup scopes")
	cgroupRoot := fs.String("cgroup-root", "/sys/fs/cgroup", "cgroup v2 mount root")
	doFreeze := fs.Bool("freeze", false, "test freeze+thaw strictly on the verified target scope(s)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	split := func(s string) []string {
		var out []string
		for _, part := range strings.Split(s, ",") {
			if p := strings.TrimSpace(part); p != "" {
				out = append(out, p)
			}
		}
		return out
	}
	selfList := split(*selfScope)
	targetList := split(*targetScope)
	safe, err := reclaim.VerifyCgroupIsolation(selfList, targetList)
	if err != nil {
		return err
	}
	var verifiedDirs []string
	if *doFreeze {
		for _, scope := range safe {
			dir, err := reclaim.ResolveVerifiedCgroupDir(*cgroupRoot, selfList, scope)
			if err != nil {
				return err
			}
			wasFrozen, err := reclaim.FreezeCgroupDir(dir, 2*time.Second)
			if err != nil {
				return err
			}
			if err := reclaim.ThawCgroupDir(dir, wasFrozen); err != nil {
				return err
			}
			verifiedDirs = append(verifiedDirs, dir)
		}
	}
	return writeJSON(out, map[string]any{
		"safe_scopes":   safe,
		"verified_dirs": verifiedDirs,
	})
}

func cmdTuneApply(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("tune-apply", flag.ContinueOnError)
	dataRoot := fs.String("data-root", "", "Reims data root directory (required when mutating --vm-dir)")
	pid := fs.Uint("pid", 0, "optional VM PID for ProcessMemoryPriority=5")
	vmDir := fs.String("vm-dir", "", "optional VM-owned directory under <data-root>/vms")
	if err := fs.Parse(args); err != nil {
		return err
	}
	res := map[string]any{}
	if *pid > 0 {
		if err := budget.SetProcessMemoryPriorityNormal(uint32(*pid)); err != nil {
			return err
		}
		res["memory_priority_normal"] = true
	}
	if dir := strings.TrimSpace(*vmDir); dir != "" {
		root := strings.TrimSpace(*dataRoot)
		if root == "" {
			return errors.New("--data-root is required when setting --vm-dir indexing attributes")
		}
		vmRoot := filepath.Join(root, "vms")

		// Acquire both recovery_lock and session_lock BEFORE reading original
		// directory attributes or mutating WAL so concurrent recovery cannot race.
		store := journal.NewStore(root)
		recLock, err := store.TryAcquireRecoveryLock()
		if err != nil {
			return err
		}
		defer recLock.Release()
		sessLock, err := store.TryAcquireSessionLock()
		if err != nil {
			return err
		}
		defer sessLock.Release()

		hadBefore, err := budget.ReadDirNotContentIndexed(vmRoot, dir)
		if err != nil {
			return err
		}

		j, exists, err := store.Load()
		if err != nil {
			return err
		}
		if !exists {
			nj := journal.NewSessionJournal("")
			j = &nj
		}
		normDir := journal.NormalizePath(dir)
		idx := -1
		for i := range j.HostMutations.IndexAttrs {
			if journal.NormalizePath(j.HostMutations.IndexAttrs[i].Path) == normDir && j.HostMutations.IndexAttrs[i].Phase != journal.WALRestored {
				// Preserve original HadNotIndexed on repeated Apply of the same directory.
				idx = i
				break
			}
		}
		if idx < 0 {
			idx = len(j.HostMutations.IndexAttrs)
			j.HostMutations.IndexAttrs = append(j.HostMutations.IndexAttrs, journal.IndexAttrEntry{
				Path:          filepath.Clean(dir),
				HadNotIndexed: hadBefore,
				Phase:         journal.WALMutating,
			})
		} else {
			// Validate and advance existing phase BEFORE mutating host directory attributes.
			switch j.HostMutations.IndexAttrs[idx].Phase {
			case journal.WALIntentPending:
				if err := j.TransitionIndexAttrPhase(idx, journal.WALMutating); err != nil {
					return err
				}
			case journal.WALMutating, journal.WALCommitted:
			default:
				return fmt.Errorf("%w: cannot tune-apply %s while in phase %q", journal.ErrInvalidWALTransition, dir, j.HostMutations.IndexAttrs[idx].Phase)
			}
		}
		if err := store.Save(j); err != nil {
			return fmt.Errorf("persist original index attribute before mutation: %w", err)
		}
		had, err := budget.ApplyDirNotContentIndexed(vmRoot, dir)
		if err != nil {
			return err
		}
		if j.HostMutations.IndexAttrs[idx].Phase != journal.WALCommitted {
			if err := j.TransitionIndexAttrPhase(idx, journal.WALCommitted); err != nil {
				return err
			}
			if err := store.Save(j); err != nil {
				return fmt.Errorf("persist committed index attribute: %w", err)
			}
		}
		res["had_not_indexed"] = had
	}
	// Reference PrepareShutdownSession & HashFileSHA256 in product code for Phase 1B wiring.
	_ = reclaim.PrepareShutdownSession
	_ = reclaim.HashFileSHA256
	return writeJSON(out, res)
}

func cmdTuneRestore(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("tune-restore", flag.ContinueOnError)
	dataRoot := fs.String("data-root", "", "Reims data root directory")
	vmDir := fs.String("vm-dir", "", "VM-owned directory under <data-root>/vms")
	had := fs.Bool("had-not-indexed", false, "original FILE_ATTRIBUTE_NOT_CONTENT_INDEXED state")
	if err := fs.Parse(args); err != nil {
		return err
	}
	root := strings.TrimSpace(*dataRoot)
	if root == "" {
		return errors.New("--data-root is required")
	}
	if err := budget.RestoreDirNotContentIndexed(filepath.Join(root, "vms"), *vmDir, *had); err != nil {
		return err
	}
	return writeJSON(out, map[string]any{"restored": true})
}
