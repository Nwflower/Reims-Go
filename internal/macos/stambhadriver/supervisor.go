package stambhadriver

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/filelock"
)

// preparePostRestoreBoot updates InstallState inside StambhaDriver.Start after
// completeRestore runs, recovering cleanly if a previous boot exited between steps.
func preparePostRestoreBoot(dir string, profile *stambhaProfile, promotedFromRestore bool) error {
	now := time.Now().UTC().Format(time.RFC3339)
	logSize := currentSerialSize(dir)

	if promotedFromRestore {
		profile.InstallState = &stambhaInstallState{
			Stage:     InstallStageFirstBoot,
			LogOffset: logSize,
			StartedAt: now,
		}
		return driver.WriteVMRecord(dir, stambhaProfileName, profile)
	}
	if profile.Restore != nil || profile.InstallState == nil {
		return nil
	}

	st := profile.InstallState
	switch st.Stage {
	case InstallStageFirstBoot:
		prog, err := readInstallSerialFrom(dir, st.LogOffset, false, false, InstallStageFirstBoot)
		if err == nil && prog.FailureReason == "" && prog.BundleRepairRestart && prog.RestartCode15 {
			st.Stage = InstallStageSetupAssistant
			st.RepairRestarted = true
		} else if err == nil && prog.DesktopOrLoginReady {
			profile.InstallState = nil
			return driver.WriteVMRecord(dir, stambhaProfileName, profile)
		}
		st.LogOffset = logSize
		st.StartedAt = now
		st.LastError = ""
		st.LastNotice = ""
		st.UserStopped = false
		return driver.WriteVMRecord(dir, stambhaProfileName, profile)

	case InstallStageSetupAssistant:
		prog, err := readInstallSerialFrom(dir, st.LogOffset, false, false, InstallStageSetupAssistant)
		if err == nil && prog.DesktopOrLoginReady {
			profile.InstallState = nil
			return driver.WriteVMRecord(dir, stambhaProfileName, profile)
		}
		st.LogOffset = logSize
		st.StartedAt = now
		st.LastError = ""
		st.LastNotice = ""
		st.UserStopped = false
		return driver.WriteVMRecord(dir, stambhaProfileName, profile)

	default:
		profile.InstallState = nil
		return driver.WriteVMRecord(dir, stambhaProfileName, profile)
	}
}

func markStambhaUserStopped(dir string) error {
	profile, err := readStambhaProfile(dir)
	if err != nil {
		return err
	}
	changed := false
	if profile.Restore != nil && !profile.Restore.UserStopped {
		profile.Restore.UserStopped = true
		changed = true
	}
	if profile.InstallState != nil && !profile.InstallState.UserStopped {
		profile.InstallState.UserStopped = true
		changed = true
	}
	if !changed {
		return nil
	}
	return driver.WriteVMRecord(dir, stambhaProfileName, profile)
}

// NeedsContinuation reports whether the named VM is in an installation or
// Setup Assistant stage that benefits from background serial tracking.
func (d *StambhaDriver) NeedsContinuation(name string) (bool, error) {
	dir, err := d.directory(name)
	if err != nil {
		return false, err
	}
	profile, err := readStambhaProfile(dir)
	if err != nil {
		return false, err
	}
	// A recorded error ends the automatic continuation: the user starts the
	// VM again, and Start clears the error when the stage may be retried.
	if profile.Restore != nil {
		return profile.Restore.Started && !profile.Restore.UserStopped && profile.Restore.LastError == "", nil
	}
	if profile.InstallState != nil && !profile.InstallState.UserStopped && profile.InstallState.LastError == "" {
		return profile.InstallState.Stage == InstallStageFirstBoot || profile.InstallState.Stage == InstallStageSetupAssistant, nil
	}
	return false, nil
}

// NeedsAutoContinue reports whether the named VM still requires automatic
// process continuation across QEMU exits (restore -> first_boot -> setup_assistant).
func (d *StambhaDriver) NeedsAutoContinue(name string) (bool, error) {
	dir, err := d.directory(name)
	if err != nil {
		return false, err
	}
	profile, err := readStambhaProfile(dir)
	if err != nil {
		return false, err
	}
	if profile.Restore != nil {
		return !profile.Restore.UserStopped && profile.Restore.LastError == "", nil
	}
	if profile.InstallState != nil && !profile.InstallState.UserStopped && profile.InstallState.LastError == "" {
		return profile.InstallState.Stage == InstallStageFirstBoot, nil
	}
	return false, nil
}

func acquireStambhaWatchLock(dir string) (func(), bool, error) {
	lock, err := os.OpenFile(filepath.Join(dir, stambhaWatchLockName), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, false, err
	}
	ok, err := filelock.TryLock(lock)
	if err != nil || !ok {
		_ = lock.Close()
		return nil, false, err
	}
	return func() {
		filelock.Unlock(lock)
		_ = lock.Close()
	}, true, nil
}

// A cursor belongs to a single supervisor and boot. Commit complete lines
// only. Preview the unterminated tail on a copy so a split write cannot leave
// a stale fatal marker, progress counter or other evidence in the parser.
type serialCursor struct {
	file          os.FileInfo
	start, offset int64
	startedAt     string
	parser        serialParser
	tail          string
	boundary      [64]byte
}

// Truncation and regrowth between two polls can hide a size decrease.
// Check only a bounded suffix of the previous snapshot in that case.
func serialBoundary(f *os.File, size int64) ([64]byte, error) {
	var b [64]byte
	n := min(size, int64(len(b)))
	_, err := f.ReadAt(b[:n], size-n)
	return b, err
}

func (c *serialCursor) read(dir string, start int64, startedAt string, stage string, dev bool) (InstallProgress, error) {
	restoring := stage == InstallStageRestoring
	f, err := os.Open(filepath.Join(dir, "serial.log"))
	if errors.Is(err, os.ErrNotExist) {
		*c = serialCursor{}
		parser := newSerialParser(restoring, dev, stage)
		return parser.progress(), nil
	}
	if err != nil {
		return InstallProgress{}, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return InstallProgress{}, err
	}

	// first_boot can advance to setup_assistant in the same process.
	newBoot := c.file == nil || c.start != start || c.startedAt != startedAt ||
		c.parser.restorePending != restoring || c.parser.devRestore != dev
	reset := newBoot || !os.SameFile(c.file, info) || info.Size() < c.file.Size()
	if !reset && (info.Size() != c.file.Size() || !info.ModTime().Equal(c.file.ModTime())) {
		boundary, err := serialBoundary(f, c.file.Size())
		if err != nil {
			return InstallProgress{}, err
		}
		reset = boundary != c.boundary
	}
	if reset {
		offset := int64(0)
		if newBoot && start > 0 && start <= info.Size() {
			offset = start
		}
		*c = serialCursor{start: start, startedAt: startedAt, offset: offset, parser: newSerialParser(restoring, dev, stage)}
	}
	c.parser.p.Stage = stage
	if c.file == nil || info.Size() != c.file.Size() {
		// Bound this snapshot even if the VM keeps writing during the scan.
		scanner := newSerialScanner(io.NewSectionReader(f, c.offset, info.Size()-c.offset))
		c.tail = ""
		scanner.Split(func(data []byte, atEOF bool) (int, []byte, error) {
			advance, token, err := bufio.ScanLines(data, atEOF)
			if advance > 0 && data[advance-1] != '\n' {
				c.tail = string(token)
				return 0, nil, nil
			}
			c.offset += int64(advance)
			return advance, token, err
		})
		for scanner.Scan() {
			c.parser.observe(scanner.Text())
		}
		if err := scanner.Err(); err != nil {
			return InstallProgress{}, err
		}
		c.boundary, err = serialBoundary(f, info.Size())
		if err != nil {
			return InstallProgress{}, err
		}
	}
	c.file = info
	snapshot := c.parser
	if c.tail != "" {
		snapshot.observe(c.tail)
	}
	return snapshot.progress(), nil
}

type superviseSession struct {
	serial             serialCursor
	dir                string
	opts               SuperviseOptions
	observeOnly        bool
	restoreTimeout     time.Duration
	silenceTimeout     time.Duration
	firstBootTimeout   time.Duration
	nowFn              func() time.Time
	livePID            func(string) (int, error)
	killProc           func(string) error
	startNext          func(context.Context) error
	stageStartedAt     time.Time
	lastSerialSize     int64
	lastSerialGrowthAt time.Time
	bootCount          int
	lastEmitSig        string
	observerExitPolls  int
}

func (s *superviseSession) resetStageTimers() {
	s.stageStartedAt = s.nowFn()
	s.lastSerialSize = currentSerialSize(s.dir)
	s.lastSerialGrowthAt = s.stageStartedAt
}

func (s *superviseSession) noteSerialGrowth() {
	if sz := currentSerialSize(s.dir); sz != s.lastSerialSize {
		s.lastSerialSize = sz
		s.lastSerialGrowthAt = s.nowFn()
	}
}

func (s *superviseSession) emitUpdate(prog InstallProgress, pid int, done bool) {
	if s.opts.OnUpdate == nil {
		return
	}
	sig := fmt.Sprintf("%s|%s|%d|%d|%d|%v|%v|%d|%v",
		prog.Stage, prog.Step, prog.Percent, prog.ImageDoneMiB, pid, prog.FrameReady, prog.DesktopOrLoginReady, s.bootCount, done)
	if sig == s.lastEmitSig && !done {
		return
	}
	s.lastEmitSig = sig
	s.opts.OnUpdate(InstallUpdate{
		Progress:  prog,
		PID:       pid,
		BootCount: s.bootCount,
		Done:      done,
	})
}

func (s *superviseSession) failRestore(reason string, kill bool) error {
	if kill && !s.observeOnly {
		_ = s.killProc(s.dir)
	}
	if !s.observeOnly {
		if release, lerr := lockStambhaDir(s.dir); lerr == nil {
			if cur, rerr := readStambhaProfile(s.dir); rerr == nil && cur.Restore != nil {
				cur.Restore.LastError = reason
				_ = driver.WriteVMRecord(s.dir, stambhaProfileName, cur)
			}
			release()
		}
	}
	return errors.New(reason)
}

func (s *superviseSession) failPostRestore(reason string, kill bool) error {
	if kill && !s.observeOnly {
		_ = s.killProc(s.dir)
	}
	if !s.observeOnly {
		if release, lerr := lockStambhaDir(s.dir); lerr == nil {
			if cur, rerr := readStambhaProfile(s.dir); rerr == nil && cur.InstallState != nil {
				cur.InstallState.LastError = reason
				_ = driver.WriteVMRecord(s.dir, stambhaProfileName, cur)
			}
			release()
		}
	}
	return errors.New(reason)
}

func (s *superviseSession) stepRestore(ctx context.Context, profile stambhaProfile, pid int) (done, retryNow bool, err error) {
	if !profile.Restore.Started {
		return true, false, nil
	}
	prog, err := s.serial.read(s.dir, profile.Restore.LogOffset, profile.Restore.StartedAt, InstallStageRestoring, profile.Restore.DevelopmentRestore)
	if err != nil {
		return false, false, err
	}
	s.emitUpdate(prog, pid, false)

	if pid != 0 {
		s.noteSerialGrowth()
		s.observerExitPolls = 0
		if prog.FailureReason != "" {
			return false, false, s.failRestore(prog.FailureReason, true)
		}
		restoreOrigin := parseRestoreStartedAt(profile.Restore.StartedAt, s.stageStartedAt)
		if s.nowFn().Sub(restoreOrigin) > s.restoreTimeout {
			return false, false, s.failRestore(fmt.Sprintf("ARM macOS restore timed out (stage %s: time limit reached); check the serial log", InstallStageRestoring), true)
		}
		if s.nowFn().Sub(s.lastSerialGrowthAt) > s.silenceTimeout {
			return false, false, s.failRestore(fmt.Sprintf("ARM macOS restore timed out (stage %s: %s); check the serial log", InstallStageRestoring, formatSilenceRule(s.silenceTimeout)), true)
		}
		return false, false, nil
	}

	// Re-read after process exit so trailing lines are never missed.
	profile, err = readStambhaProfile(s.dir)
	if err != nil {
		return false, false, err
	}
	if profile.Restore == nil {
		s.resetStageTimers()
		s.bootCount++
		return false, true, nil
	}
	if profile.Restore.UserStopped {
		return true, false, nil
	}
	if profile.Restore.LastError != "" && s.observeOnly {
		return false, false, errors.New(conciseInstallError(profile.Restore.LastError))
	}
	if s.observeOnly {
		s.observerExitPolls++
		if s.observerExitPolls > 30 {
			return false, false, errors.New("ARM macOS restore exited and continuation did not start")
		}
		return false, false, nil
	}

	var promoteErr error
	release, lerr := lockStambhaDir(s.dir)
	if lerr != nil {
		return false, false, lerr
	}
	curPID, pidErr := s.livePID(s.dir)
	curProfile, readErr := readStambhaProfile(s.dir)
	if pidErr != nil {
		release()
		return false, false, pidErr
	}
	if readErr != nil {
		release()
		return false, false, readErr
	}
	if curPID == 0 && curProfile.Restore != nil {
		if curProfile.Restore.UserStopped {
			release()
			return true, false, nil
		}
		finalProg, readErr := s.serial.read(s.dir, curProfile.Restore.LogOffset, curProfile.Restore.StartedAt, InstallStageRestoring, curProfile.Restore.DevelopmentRestore)
		if readErr != nil {
			release()
			return false, false, readErr
		}
		if finalProg.FailureReason != "" {
			curProfile.Restore.LastError = finalProg.FailureReason
			_ = driver.WriteVMRecord(s.dir, stambhaProfileName, curProfile)
			release()
			return false, false, errors.New(finalProg.FailureReason)
		}
		if compErr := completeRestore(s.dir, &curProfile); compErr != nil {
			curProfile.Restore.LastError = compErr.Error()
			_ = driver.WriteVMRecord(s.dir, stambhaProfileName, curProfile)
			release()
			return false, false, compErr
		}
		promoteErr = preparePostRestoreBoot(s.dir, &curProfile, true)
	}
	release()
	if promoteErr != nil {
		return false, false, promoteErr
	}
	s.bootCount++
	s.resetStageTimers()
	if err := s.startNext(ctx); err != nil {
		return false, false, s.failPostRestore(err.Error(), false)
	}
	return false, true, nil
}

func (s *superviseSession) stepFirstBoot(ctx context.Context, prog InstallProgress, pid int) (done, retryNow bool, err error) {
	if pid != 0 {
		s.noteSerialGrowth()
		s.observerExitPolls = 0
		if prog.FailureReason != "" {
			return false, false, s.failPostRestore(prog.FailureReason, true)
		}
		if prog.FrameReady {
			if !s.observeOnly {
				if release, lerr := lockStambhaDir(s.dir); lerr == nil {
					if cur, rerr := readStambhaProfile(s.dir); rerr == nil && cur.InstallState != nil {
						if prog.DesktopOrLoginReady {
							cur.InstallState = nil
						} else {
							cur.InstallState.Stage = InstallStageSetupAssistant
						}
						_ = driver.WriteVMRecord(s.dir, stambhaProfileName, cur)
					}
					release()
				}
			}
			if s.opts.StopAtFrameReady || prog.DesktopOrLoginReady {
				prog.Stage = InstallStageSetupAssistant
				if prog.DesktopOrLoginReady {
					prog.Stage = InstallStageReady
				}
				prog.Summary = summarizeInstallProgress(prog)
				s.emitUpdate(prog, pid, true)
				return true, false, nil
			}
			s.resetStageTimers()
			return false, true, nil
		}
		if s.nowFn().Sub(s.stageStartedAt) > s.firstBootTimeout {
			return false, false, s.failPostRestore(fmt.Sprintf("ARM macOS first-boot setup timed out (stage %s: time limit reached); check the serial log", InstallStageFirstBoot), true)
		}
		if s.nowFn().Sub(s.lastSerialGrowthAt) > s.silenceTimeout {
			return false, false, s.failPostRestore(fmt.Sprintf("ARM macOS first-boot setup timed out (stage %s: %s); check the serial log", InstallStageFirstBoot, formatSilenceRule(s.silenceTimeout)), true)
		}
		return false, false, nil
	}

	profile, err := readStambhaProfile(s.dir)
	if err != nil {
		return false, false, err
	}
	if profile.InstallState == nil || profile.InstallState.Stage != InstallStageFirstBoot {
		s.resetStageTimers()
		s.bootCount++
		return false, true, nil
	}
	if profile.InstallState.UserStopped {
		return true, false, nil
	}
	if profile.InstallState.LastError != "" && s.observeOnly {
		return false, false, errors.New(conciseInstallError(profile.InstallState.LastError))
	}
	if s.observeOnly {
		s.observerExitPolls++
		if s.observerExitPolls > 30 {
			return false, false, errors.New("ARM macOS first-boot exited and continuation did not start")
		}
		return false, false, nil
	}

	release, lerr := lockStambhaDir(s.dir)
	if lerr != nil {
		return false, false, lerr
	}
	curPID, pidErr := s.livePID(s.dir)
	curProfile, readErr := readStambhaProfile(s.dir)
	if pidErr != nil {
		release()
		return false, false, pidErr
	}
	if readErr != nil {
		release()
		return false, false, readErr
	}
	if curPID == 0 && curProfile.InstallState != nil && curProfile.InstallState.Stage == InstallStageFirstBoot {
		if curProfile.InstallState.UserStopped {
			release()
			return true, false, nil
		}
		finalProg, readErr := s.serial.read(s.dir, curProfile.InstallState.LogOffset, curProfile.InstallState.StartedAt, InstallStageFirstBoot, false)
		if readErr != nil {
			release()
			return false, false, readErr
		}
		if finalProg.FailureReason != "" {
			curProfile.InstallState.LastError = finalProg.FailureReason
			_ = driver.WriteVMRecord(s.dir, stambhaProfileName, curProfile)
			release()
			return false, false, errors.New(finalProg.FailureReason)
		}
		if curProfile.InstallState.RepairRestarted || !finalProg.BundleRepairRestart || !finalProg.RestartCode15 {
			msg := "ARM macOS exited during first-boot graphics setup; check the serial log"
			curProfile.InstallState.LastError = msg
			_ = driver.WriteVMRecord(s.dir, stambhaProfileName, curProfile)
			release()
			return false, false, errors.New(msg)
		}
		curProfile.InstallState = &stambhaInstallState{
			Stage:           InstallStageSetupAssistant,
			RepairRestarted: true,
			LogOffset:       currentSerialSize(s.dir),
			StartedAt:       s.nowFn().UTC().Format(time.RFC3339),
		}
		if werr := driver.WriteVMRecord(s.dir, stambhaProfileName, curProfile); werr != nil {
			release()
			return false, false, werr
		}
	}
	release()
	s.bootCount++
	s.resetStageTimers()
	if err := s.startNext(ctx); err != nil {
		return false, false, s.failPostRestore(err.Error(), false)
	}
	return false, true, nil
}

func (s *superviseSession) stepSetupAssistant(st *stambhaInstallState, prog InstallProgress, pid int) (done bool, err error) {
	if pid != 0 {
		if prog.FailureReason != "" {
			return false, s.failPostRestore(prog.FailureReason, true)
		}
		if prog.DesktopOrLoginReady {
			if !s.observeOnly {
				if release, lerr := lockStambhaDir(s.dir); lerr == nil {
					if cur, rerr := readStambhaProfile(s.dir); rerr == nil {
						cur.InstallState = nil
						_ = driver.WriteVMRecord(s.dir, stambhaProfileName, cur)
					}
					release()
				}
			}
			prog.Stage = InstallStageReady
			prog.Summary = summarizeInstallProgress(prog)
			s.emitUpdate(prog, pid, true)
			return true, nil
		}
		if prog.FrameReady && (s.opts.StopAtFrameReady || s.opts.StopAtFirstFrame) {
			s.emitUpdate(prog, pid, true)
			return true, nil
		}
		if !prog.FrameReady && s.nowFn().Sub(s.stageStartedAt) > s.firstBootTimeout {
			return false, s.failPostRestore(fmt.Sprintf("ARM macOS did not open its accelerated display window within the startup timeout (stage %s: time limit reached)", InstallStageSetupAssistant), true)
		}
		return false, nil
	}

	finalProg, err := s.serial.read(s.dir, st.LogOffset, st.StartedAt, InstallStageSetupAssistant, false)
	if err != nil {
		return false, err
	}
	if finalProg.FailureReason != "" {
		return false, s.failPostRestore(finalProg.FailureReason, false)
	}
	if !s.observeOnly {
		if release, lerr := lockStambhaDir(s.dir); lerr == nil {
			if cur, rerr := readStambhaProfile(s.dir); rerr == nil && cur.InstallState != nil {
				if finalProg.DesktopOrLoginReady {
					cur.InstallState = nil
				} else if finalProg.WatchdogReset {
					cur.InstallState.LastNotice = "watchdog_reset"
				}
				_ = driver.WriteVMRecord(s.dir, stambhaProfileName, cur)
			}
			release()
		}
	}
	if (s.opts.StopAtFrameReady || s.opts.StopAtFirstFrame) && !finalProg.FrameReady {
		return false, errors.New("ARM macOS exited before opening Setup Assistant; check the serial log")
	}
	s.emitUpdate(finalProg, 0, true)
	return true, nil
}

// SuperviseInstall watches a running Stambha VM through IPSW restore, automatic
// promotion, first-boot Metal bundle repair, and Setup Assistant frame readiness.
func (d *StambhaDriver) SuperviseInstall(ctx context.Context, name string, opts SuperviseOptions) error {
	dir, err := d.directory(name)
	if err != nil {
		return err
	}
	poll := opts.PollInterval
	if poll <= 0 {
		poll = defaultSupervisePoll
	}
	s := &superviseSession{
		dir:              dir,
		opts:             opts,
		observeOnly:      opts.ObserveOnly,
		restoreTimeout:   opts.RestoreTimeout,
		silenceTimeout:   opts.RestoreSilenceTimeout,
		firstBootTimeout: opts.FirstBootTimeout,
		nowFn:            opts.Now,
		livePID:          opts.LivePID,
		killProc:         opts.KillProcess,
		startNext:        opts.StartNext,
		bootCount:        1,
	}
	if s.restoreTimeout <= 0 {
		s.restoreTimeout = DefaultRestoreTimeout
	}
	if s.silenceTimeout <= 0 {
		s.silenceTimeout = DefaultRestoreSilenceTimeout
	}
	if s.firstBootTimeout <= 0 {
		s.firstBootTimeout = DefaultFirstBootTimeout
	}
	if s.nowFn == nil {
		s.nowFn = time.Now
	}
	if s.livePID == nil {
		s.livePID = func(vmDir string) (int, error) {
			proc, err := stambhaLiveProcess(vmDir)
			return proc.PID, err
		}
	}
	if s.killProc == nil {
		s.killProc = func(vmDir string) error {
			proc, err := stambhaLiveProcess(vmDir)
			if err != nil || proc.PID == 0 {
				return err
			}
			return proc.kill()
		}
	}
	if s.startNext == nil {
		s.startNext = func(startCtx context.Context) error {
			_, err := d.Start(startCtx, driver.StartRequest{Ref: driver.NewVMRef(d.ID(), name)})
			return err
		}
	}

	if !s.observeOnly {
		releaseWatch, acquired, lockErr := acquireStambhaWatchLock(dir)
		if lockErr != nil {
			return lockErr
		}
		if !acquired {
			if !opts.StopAtFrameReady && !opts.StopAtFirstFrame {
				return ErrAlreadySupervised
			}
			s.observeOnly = true
		} else {
			defer releaseWatch()
		}
	}

	s.resetStageTimers()
	ticker := time.NewTicker(poll)
	defer ticker.Stop()

	for {
		profile, err := readStambhaProfile(dir)
		if err != nil {
			return err
		}
		if (profile.Restore != nil && profile.Restore.UserStopped) || (profile.InstallState != nil && profile.InstallState.UserStopped) {
			return nil
		}
		pid, err := s.livePID(dir)
		if err != nil {
			return err
		}
		if profile.Restore == nil && profile.InstallState == nil {
			prog := InstallProgress{Stage: InstallStageReady, Percent: 100, FrameReady: true, DesktopOrLoginReady: true}
			prog.Summary = summarizeInstallProgress(prog)
			s.emitUpdate(prog, pid, true)
			return nil
		}

		var done, retryNow bool
		if profile.Restore != nil {
			done, retryNow, err = s.stepRestore(ctx, profile, pid)
		} else if profile.InstallState != nil {
			st := profile.InstallState
			prog, serr := s.serial.read(dir, st.LogOffset, st.StartedAt, st.Stage, false)
			if serr != nil {
				return serr
			}
			s.emitUpdate(prog, pid, false)
			switch st.Stage {
			case InstallStageFirstBoot:
				done, retryNow, err = s.stepFirstBoot(ctx, prog, pid)
			case InstallStageSetupAssistant:
				done, err = s.stepSetupAssistant(st, prog, pid)
			default:
				return nil
			}
		}
		if err != nil || done {
			return err
		}
		if retryNow {
			continue
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}
