//go:build darwin

package appinstall

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type bundleProof struct {
	TeamIdentifier string
	CodeDirectory  string
	ExecutableSHA  string
}

// installHooks isolate external effects so package tests can exercise the
// copy/verify/rollback transaction using temporary application bundles.
type installHooks struct {
	verify       func(context.Context, bundleMetadata, installIdentity) (bundleProof, error)
	copyBundle   func(context.Context, string, string) error
	running      func(context.Context, string, string) (bool, error)
	terminate    func(context.Context, string, string) (bool, error)
	waitStopped  func(context.Context, string, string) (bool, error)
	launch       func(context.Context, string) (started bool, err error)
	waitRunning  func(context.Context, string, string) (bool, error)
	scheduleExit func(context.Context, installPlan) error
	remove       func(string) error
}

func executePlan(ctx context.Context, plan installPlan, hooks installHooks) (Result, error) {
	result := Result{Disposition: Continue, SourcePath: plan.Source.Path, TargetPath: plan.TargetPath}
	if err := validateInstallPlan(plan); err != nil {
		return result, err
	}
	if err := requireInstallHooks(hooks); err != nil {
		return result, err
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	sourceProof, err := hooks.verify(ctx, plan.Source, plan.Identity)
	if err != nil {
		return result, fmt.Errorf("appinstall: verify source app: %w", err)
	}
	if sourceProof.ExecutableSHA == "" || sourceProof.CodeDirectory == "" {
		return result, fmt.Errorf("%w: incomplete source proof", ErrBundleConflict)
	}

	target, targetErr := readBundle(plan.TargetPath)
	if errors.Is(targetErr, os.ErrNotExist) {
		targetErr = nil
	} else if targetErr == nil {
		if !matchesInstallIdentity(target, plan.Identity) {
			return result, fmt.Errorf("%w: %s", ErrBundleConflict, plan.TargetPath)
		}
	} else {
		return result, fmt.Errorf("appinstall: inspect existing target: %w", targetErr)
	}
	targetExists := targetErr == nil && target.Path != ""
	if targetExists != plan.TargetExists {
		return result, errors.New("appinstall: install target changed during inspection")
	}

	var targetProof bundleProof
	if targetExists {
		targetProof, err = hooks.verify(ctx, target, plan.Identity)
		if err != nil {
			return result, fmt.Errorf("appinstall: verify installed target: %w", err)
		}
		if targetProof.ExecutableSHA == "" || targetProof.CodeDirectory == "" || targetProof.TeamIdentifier != sourceProof.TeamIdentifier {
			return result, fmt.Errorf("%w: installed app signing identity differs", ErrBundleConflict)
		}
		if installedBuildIsNewer(target, plan.Source) || proofEqual(targetProof, sourceProof) {
			active, err := hooks.running(ctx, plan.Identity.BundleID, plan.TargetPath)
			if err != nil {
				return result, fmt.Errorf("appinstall: inspect installed process: %w", err)
			}
			if !active {
				result.Disposition, err = launchInstalled(ctx, plan, hooks, targetProof)
				if err != nil {
					return result, err
				}
			}
			return finishInstall(plan, hooks, result)
		}
	}

	parent := filepath.Dir(plan.TargetPath)
	if err := ensureRealDirectory(parent, 0755); err != nil {
		return result, fmt.Errorf("appinstall: prepare Applications directory: %w", err)
	}
	if !writableDirectory(parent) {
		return result, fmt.Errorf("%w: %s", ErrInstallAccess, parent)
	}
	stageRoot, err := os.MkdirTemp(parent, ".mimac-install-")
	if err != nil {
		return result, fmt.Errorf("appinstall: create staging directory: %w", err)
	}
	preserveStage := false
	defer func() {
		if !preserveStage {
			_ = hooks.remove(stageRoot)
		}
	}()
	if err := os.Chmod(stageRoot, 0700); err != nil {
		return result, err
	}
	stageBundle := filepath.Join(stageRoot, plan.Identity.Name+".app")
	if err := hooks.copyBundle(ctx, plan.Source.Path, stageBundle); err != nil {
		return result, fmt.Errorf("%w: %w", ErrCopy, err)
	}
	staged, err := readBundle(stageBundle)
	if err != nil {
		return result, fmt.Errorf("appinstall: read staged app identity: %w", err)
	}
	if !matchesInstallIdentity(staged, plan.Identity) {
		return result, fmt.Errorf("%w: staged app identity changed", ErrBundleConflict)
	}
	stageProof, err := hooks.verify(ctx, staged, plan.Identity)
	if err != nil {
		return result, fmt.Errorf("appinstall: verify staged app: %w", err)
	}
	if !proofEqual(stageProof, sourceProof) {
		return result, fmt.Errorf("%w: staged proof differs from source", ErrBundleConflict)
	}

	oldBundle := filepath.Join(stageRoot, "Previous-"+plan.Identity.Name+".app")
	preserveBackup := func() {
		if !targetExists {
			return
		}
		info, err := os.Lstat(oldBundle)
		preserveStage = !errors.Is(err, os.ErrNotExist)
		if err == nil && info.IsDir() {
			result.BackupPath = oldBundle
		}
	}
	restore := func(cause error) (Result, error) {
		if err := os.Rename(oldBundle, plan.TargetPath); err != nil {
			preserveBackup()
			result.Disposition = RestoreFailed
			return result, fmt.Errorf("%w; restore old app from %s: %v", cause, oldBundle, err)
		}
		return result, cause
	}
	rollbackInstall := func(cause error) (Result, error) {
		if err := hooks.remove(plan.TargetPath); err != nil {
			cause = fmt.Errorf("%w; remove incomplete installation: %v", cause, err)
		}
		if targetExists {
			return restore(cause)
		}
		return result, cause
	}
	if targetExists {
		if err := stopExactTarget(ctx, plan, hooks); err != nil {
			if errors.Is(err, errNeedsUserToQuit) {
				result.Disposition = NeedsUserToQuit
				return result, nil
			}
			return result, err
		}
		// Re-read the old target after it has stopped. Never move a changed or
		// newly active app out from under another process.
		current, err := readBundle(plan.TargetPath)
		if err != nil {
			return result, fmt.Errorf("appinstall: recheck target before replacement: %w", err)
		}
		currentProof, err := hooks.verify(ctx, current, plan.Identity)
		if err != nil || !proofEqual(currentProof, targetProof) {
			if err == nil {
				err = ErrBundleConflict
			}
			return result, fmt.Errorf("appinstall: installed app changed while replacement was prepared: %w", err)
		}
		active, err := hooks.running(ctx, plan.Identity.BundleID, plan.TargetPath)
		if err != nil {
			return result, fmt.Errorf("appinstall: recheck target process: %w", err)
		}
		if active {
			result.Disposition = NeedsUserToQuit
			return result, nil
		}
		if err := os.Rename(plan.TargetPath, oldBundle); err != nil {
			return result, fmt.Errorf("appinstall: preserve old app before update: %w", err)
		}
		if err := ctx.Err(); err != nil {
			return restore(err)
		}
	} else {
		if _, err := os.Lstat(plan.TargetPath); err == nil {
			return result, fmt.Errorf("%w: install target appeared during staging", ErrBundleConflict)
		} else if !errors.Is(err, os.ErrNotExist) {
			return result, fmt.Errorf("appinstall: recheck empty target path: %w", err)
		}
		active, err := hooks.running(ctx, plan.Identity.BundleID, plan.TargetPath)
		if err != nil {
			return result, fmt.Errorf("appinstall: check target process before first install: %w", err)
		}
		if active {
			result.Disposition = NeedsUserToQuit
			return result, nil
		}
	}
	if err := os.Rename(stageBundle, plan.TargetPath); err != nil {
		err = fmt.Errorf("appinstall: install staged app: %w", err)
		if targetExists {
			return restore(err)
		}
		return result, err
	}
	if err := ctx.Err(); err != nil {
		return rollbackInstall(err)
	}
	installed, err := readBundle(plan.TargetPath)
	if err == nil {
		var installedProof bundleProof
		installedProof, err = hooks.verify(ctx, installed, plan.Identity)
		if err == nil && !proofEqual(installedProof, sourceProof) {
			err = fmt.Errorf("%w: installed proof differs from source", ErrBundleConflict)
		}
	}
	if err != nil {
		return rollbackInstall(fmt.Errorf("appinstall: verify installed app: %w", err))
	}
	result.Disposition, err = launchInstalled(ctx, plan, hooks, sourceProof)
	if err != nil {
		if result.Disposition == Continue {
			return rollbackInstall(err)
		}
		preserveBackup()
		return result, err
	}
	return finishInstall(plan, hooks, result)
}

// Only a request that never started is safe to undo. Even a negative process
// snapshot cannot exclude a late launch once the request has been submitted.
func launchInstalled(ctx context.Context, plan installPlan, hooks installHooks, expected bundleProof) (Disposition, error) {
	if err := ctx.Err(); err != nil {
		return Continue, err
	}
	started, err := hooks.launch(ctx, plan.TargetPath)
	if !started {
		return Continue, fmt.Errorf("%w: %w", ErrLaunchStart, err)
	}
	if err == nil {
		var active bool
		active, err = hooks.waitRunning(ctx, plan.Identity.BundleID, plan.TargetPath)
		if err == nil && active {
			return Relaunch, nil
		}
		if err == nil {
			err = errors.New("destination process not observed before timeout")
		}
	}

	check, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	target, proofErr := readBundle(plan.TargetPath)
	if proofErr == nil {
		var proof bundleProof
		proof, proofErr = hooks.verify(check, target, plan.Identity)
		if proofErr == nil && (!matchesInstallIdentity(target, plan.Identity) || !proofEqual(proof, expected)) {
			proofErr = ErrBundleConflict
		}
	}
	active, queryErr := hooks.running(check, plan.Identity.BundleID, plan.TargetPath)
	if proofErr == nil && queryErr == nil && active {
		return RunningAfterError, fmt.Errorf("appinstall: verified target running after launch error: %w", err)
	}
	return LaunchUnconfirmed, fmt.Errorf("appinstall: launch unconfirmed: %w", errors.Join(err, proofErr, queryErr))
}

func finishInstall(plan installPlan, hooks installHooks, result Result) (Result, error) {
	result.Disposition = Relaunch
	if err := hooks.scheduleExit(context.Background(), plan); err != nil {
		return result, fmt.Errorf("appinstall: %s is running; manually eject %s: %w", plan.TargetPath, plan.Image.MountPoint, err)
	}
	return result, nil
}

func stopExactTarget(ctx context.Context, plan installPlan, hooks installHooks) error {
	active, err := hooks.running(ctx, plan.Identity.BundleID, plan.TargetPath)
	if err != nil {
		return fmt.Errorf("appinstall: inspect installed process: %w", err)
	}
	if !active {
		return nil
	}
	accepted, err := hooks.terminate(ctx, plan.Identity.BundleID, plan.TargetPath)
	if err != nil {
		return fmt.Errorf("appinstall: request normal app termination: %w", err)
	}
	if !accepted {
		return errNeedsUserToQuit
	}
	stopped, err := hooks.waitStopped(ctx, plan.Identity.BundleID, plan.TargetPath)
	if err != nil {
		return fmt.Errorf("appinstall: wait for normal app termination: %w", err)
	}
	if !stopped {
		return errNeedsUserToQuit
	}
	return nil
}

func validateInstallPlan(plan installPlan) error {
	if !filepath.IsAbs(plan.Source.Path) || !filepath.IsAbs(plan.TargetPath) || filepath.Clean(plan.Source.Path) == filepath.Clean(plan.TargetPath) {
		return errors.New("appinstall: invalid source or target path")
	}
	wholeDevice, wholeDeviceOK := wholeDiskDevice(plan.Image.VolumeDevice)
	if !matchesInstallIdentity(plan.Source, plan.Identity) || plan.SourcePID <= 0 || !validDiskDevice(plan.Image.VolumeDevice) ||
		!validDiskDevice(plan.Image.Device) || !wholeDeviceOK || wholeDevice != plan.Image.Device ||
		!filepath.IsAbs(plan.Image.ImagePath) || !strings.EqualFold(filepath.Ext(plan.Image.ImagePath), ".dmg") ||
		!filepath.IsAbs(plan.Image.MountPoint) || !pathWithin(plan.Image.MountPoint, plan.Source.Path) {
		return errors.New("appinstall: incomplete installation plan")
	}
	return nil
}

func requireInstallHooks(hooks installHooks) error {
	if hooks.verify == nil || hooks.copyBundle == nil || hooks.running == nil || hooks.terminate == nil || hooks.waitStopped == nil ||
		hooks.launch == nil || hooks.waitRunning == nil || hooks.scheduleExit == nil || hooks.remove == nil {
		return errors.New("appinstall: incomplete execution hooks")
	}
	return nil
}

var unifiedReleaseVersion = regexp.MustCompile(`^0\.([0-9]{4}\.[0-9]{2}\.[0-9]{2})(\.[0-9]{2}){3}$`)
var legacyReleaseDay = regexp.MustCompile(`^[0-9]{4}\.[0-9]{2}\.[0-9]{2}$`)

func unifiedReleaseDay(bundle bundleMetadata) string {
	if bundle.Version == bundle.Build {
		if match := unifiedReleaseVersion.FindStringSubmatch(bundle.Version); match != nil {
			return match[1]
		}
	}
	return ""
}

func installedBuildIsNewer(target, source bundleMetadata) bool {
	// A minute-stamped release succeeds every legacy build on the same day.
	if day := unifiedReleaseDay(target); day != "" && legacyReleaseDay.MatchString(source.Version) {
		return day >= source.Version
	}
	if day := unifiedReleaseDay(source); day != "" && legacyReleaseDay.MatchString(target.Version) {
		return target.Version > day
	}
	version := compareVersions(target.Version, source.Version)
	if version != 0 {
		return version > 0
	}
	return compareVersions(target.Build, source.Build) > 0
}

func matchesInstallIdentity(bundle bundleMetadata, identity installIdentity) bool {
	return bundle.BundleID == identity.BundleID && bundle.BundleName == identity.Name && filepath.Base(bundle.Path) == identity.Name+".app"
}

func proofEqual(left, right bundleProof) bool {
	return left.TeamIdentifier == right.TeamIdentifier && left.CodeDirectory == right.CodeDirectory && left.ExecutableSHA == right.ExecutableSHA
}

func compareVersions(left, right string) int {
	leftParts, rightParts := strings.Split(left, "."), strings.Split(right, ".")
	for index := 0; index < len(leftParts) || index < len(rightParts); index++ {
		var a, b uint64
		if index < len(leftParts) {
			if leftParts[index] != "" {
				parsed, err := strconv.ParseUint(leftParts[index], 10, 64)
				if err != nil {
					return 0
				}
				a = parsed
			}
		}
		if index < len(rightParts) {
			if rightParts[index] != "" {
				parsed, err := strconv.ParseUint(rightParts[index], 10, 64)
				if err != nil {
					return 0
				}
				b = parsed
			}
		}
		if a < b {
			return -1
		}
		if a > b {
			return 1
		}
	}
	return 0
}

var transactionWait = 20 * time.Second
