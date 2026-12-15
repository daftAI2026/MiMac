//go:build darwin

package permissionguide

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/ebitengine/purego/cstrings"
	"github.com/ebitengine/purego/objc"
)

var signedRegistrationHash = regexp.MustCompile(`(?m)^CDHash=([0-9a-f]{40})$`)

const registrationRepairProofTTL = 30 * time.Second

const registrationStreamEvidenceGrace = 100 * time.Millisecond

func ownRegistrationBundle(service RegistrationService) (string, bool) {
	if !validRegistrationRepairService(service) {
		return "", false
	}
	bundleID, ok := MainBundleIdentifier()
	return bundleID, ok && (bundleID == "dev.mimac.app" || bundleID == "dev.mimac.app.dev")
}

// PrepareRegistrationRepair runs a fresh, read-only preflight worker and captures
// the exact older/current code-hash mismatch for one service. It never writes
// TCC state. No proof is returned unless the probe is freshly denied and the
// current packaged app's signing identity matches the log evidence.
func PrepareRegistrationRepair(ctx context.Context, bundlePath string, service RegistrationService) (*RegistrationRepairProof, error) {
	bundleID, ok := ownRegistrationBundle(service)
	if !ok {
		return nil, nil
	}
	runningBundle, err := registrationAppBundle()
	if err != nil || filepath.Clean(bundlePath) != runningBundle || !uniqueRunningRegistrationIdentity(bundleID, runningBundle) {
		return nil, nil
	}
	currentHash, err := registrationBundleHash(ctx, runningBundle)
	if err != nil {
		return nil, nil
	}
	proof := &RegistrationRepairProof{
		bundlePath:      runningBundle,
		bundleID:        bundleID,
		service:         service,
		currentCodeHash: currentHash,
		preparedAt:      time.Now(),
	}
	watcher := startRegistrationChangeWatcher(proof, currentHash)
	if watcher == nil {
		return nil, nil
	}
	select {
	case err := <-watcher.ready:
		if err != nil {
			DiscardRegistrationRepairProof(proof)
			return nil, nil
		}
	case <-ctx.Done():
		DiscardRegistrationRepairProof(proof)
		return nil, ctx.Err()
	}

	probe, err := runRegistrationProbe(ctx, runningBundle, service)
	if err != nil {
		DiscardRegistrationRepairProof(proof)
		return nil, err
	}
	if probe.status != "denied" {
		DiscardRegistrationRepairProof(proof)
		return nil, nil
	}
	if !uniqueRunningRegistrationIdentity(bundleID, runningBundle) {
		DiscardRegistrationRepairProof(proof)
		return nil, nil
	}
	evidence := watcher.evidenceAfterFreshProbe(ctx, probe.startedAt)
	if evidence.Mutated || evidence.CurrentWrite || !evidence.Stale ||
		!strings.EqualFold(evidence.CurrentCodeHash, currentHash) || evidence.StaleCodeHash == "" ||
		strings.EqualFold(evidence.StaleCodeHash, evidence.CurrentCodeHash) || proof.invalidated.Load() {
		DiscardRegistrationRepairProof(proof)
		return nil, nil
	}
	proof.staleCodeHash = evidence.StaleCodeHash
	return proof, nil
}

// RepairRegistration consumes one proof and resets the
// matching service only while the running process still reads it as denied.
// Keep the observation alive while verifying the installed identity again.
// This function runs on the repair worker.
func RepairRegistration(ctx context.Context, proof *RegistrationRepairProof, access RegistrationAccess) (bool, error) {
	if proof == nil {
		return false, nil
	}
	defer DiscardRegistrationRepairProof(proof)
	if access != RegistrationAccessDenied || !proof.Valid(time.Now()) {
		return false, nil
	}
	runningBundle, err := registrationAppBundle()
	if err != nil {
		return false, nil
	}
	bundleID, ok := ownRegistrationBundle(proof.service)
	if !ok || bundleID != proof.bundleID {
		return false, nil
	}
	if filepath.Clean(proof.bundlePath) != runningBundle {
		return false, nil
	}
	currentHash, err := registrationBundleHash(ctx, runningBundle)
	if err != nil || !strings.EqualFold(currentHash, proof.currentCodeHash) ||
		!uniqueRunningRegistrationIdentity(bundleID, runningBundle) {
		return false, nil
	}
	if !proof.consume(time.Now(), runningBundle, proof.service, access) {
		return false, nil
	}
	if err := resetOwnRegistration(ctx, proof.service); err != nil {
		return false, err
	}
	return true, nil
}

// DiscardRegistrationRepairProof stops the bounded registration watcher.
func DiscardRegistrationRepairProof(proof *RegistrationRepairProof) {
	if proof == nil {
		return
	}
	proof.invalidated.Store(true)
	if proof.watcherCancel != nil {
		proof.watcherCancel()
	}
}

func resetOwnRegistration(ctx context.Context, service RegistrationService) error {
	bundleID, ok := ownRegistrationBundle(service)
	if !ok {
		return errors.New("unsupported permission registration identity")
	}
	return runRegistrationReset(ctx, func(ctx context.Context) error {
		return exec.CommandContext(ctx, "/usr/bin/tccutil", "reset", string(service), bundleID).Run()
	})
}

// Wait for the scoped system command's receipt on the repair worker. Callers
// must keep the corresponding drag disabled until the system page is observed
// again; command completion alone does not prove the Settings list refreshed.
func runRegistrationReset(parent context.Context, run func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(parent, 4*time.Second)
	defer cancel()
	err := run(ctx)
	if err != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

// uniqueRunningRegistrationIdentity requires one running process and one
// registered application URL, both for this exact bundle.
func uniqueRunningRegistrationIdentity(bundleID, bundlePath string) bool {
	if bundleID == "" || bundlePath == "" || loadAppKitFramework() != nil {
		return false
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	poolClass, appClass, stringClass := objc.GetClass("NSAutoreleasePool"), objc.GetClass("NSRunningApplication"), objc.GetClass("NSString")
	if poolClass == 0 || appClass == 0 || stringClass == 0 {
		return false
	}
	pool := objc.ID(poolClass).Send(objc.RegisterName("alloc")).Send(objc.RegisterName("init"))
	if pool == 0 {
		return false
	}
	defer pool.Send(objc.RegisterName("drain"))
	identifier := objc.Send[objc.ID](objc.ID(stringClass), objc.RegisterName("stringWithUTF8String:"), bundleID+"\x00")
	selector := objc.RegisterName("runningApplicationsWithBundleIdentifier:")
	if identifier == 0 || !objc.Send[bool](objc.ID(appClass), objc.RegisterName("respondsToSelector:"), selector) {
		return false
	}
	applications := objc.Send[objc.ID](objc.ID(appClass), selector, identifier)
	if applications == 0 || !objc.Send[bool](applications, objc.RegisterName("respondsToSelector:"), objc.RegisterName("count")) ||
		!objc.Send[bool](applications, objc.RegisterName("respondsToSelector:"), objc.RegisterName("objectAtIndex:")) ||
		objc.Send[uintptr](applications, objc.RegisterName("count")) != 1 {
		return false
	}
	application := objc.Send[objc.ID](applications, objc.RegisterName("objectAtIndex:"), uintptr(0))
	if application == 0 {
		return false
	}
	for _, name := range []string{"isTerminated", "processIdentifier", "bundleIdentifier", "bundleURL"} {
		if !objc.Send[bool](application, objc.RegisterName("respondsToSelector:"), objc.RegisterName(name)) {
			return false
		}
	}
	if objc.Send[bool](application, objc.RegisterName("isTerminated")) || objc.Send[int32](application, objc.RegisterName("processIdentifier")) != int32(os.Getpid()) {
		return false
	}
	observedID := objc.Send[objc.ID](application, objc.RegisterName("bundleIdentifier"))
	if observedID == 0 || objc.Send[string](observedID, objc.RegisterName("UTF8String")) != bundleID {
		return false
	}
	url := objc.Send[objc.ID](application, objc.RegisterName("bundleURL"))
	if url == 0 || !objc.Send[bool](url, objc.RegisterName("respondsToSelector:"), objc.RegisterName("path")) {
		return false
	}
	path := objc.Send[objc.ID](url, objc.RegisterName("path"))
	if path == 0 {
		return false
	}
	observedPath := objc.Send[string](path, objc.RegisterName("UTF8String"))
	canonical, err := filepath.EvalSymlinks(observedPath)
	if err != nil {
		return false
	}
	if filepath.Clean(canonical) != filepath.Clean(bundlePath) {
		return false
	}
	workspace := objc.ID(objc.GetClass("NSWorkspace")).Send(objc.RegisterName("sharedWorkspace"))
	registeredURLs := objc.RegisterName("URLsForApplicationsWithBundleIdentifier:")
	if workspace == 0 || !objc.Send[bool](workspace, objc.RegisterName("respondsToSelector:"), registeredURLs) {
		return false
	}
	urls := objc.Send[objc.ID](workspace, registeredURLs, identifier)
	if urls == 0 || objc.Send[uintptr](urls, objc.RegisterName("count")) != 1 {
		return false
	}
	registered := objc.Send[objc.ID](urls, objc.RegisterName("objectAtIndex:"), uintptr(0))
	if registered == 0 || !objc.Send[bool](registered, objc.RegisterName("isFileURL")) {
		return false
	}
	registeredPath := cstrings.NSStringToString(registered.Send(objc.RegisterName("path")))
	resolved, err := filepath.EvalSymlinks(registeredPath)
	return err == nil && filepath.Clean(resolved) == filepath.Clean(bundlePath)
}

type registrationProbe struct {
	status    string
	startedAt time.Time
}

func runRegistrationProbe(ctx context.Context, bundle string, service RegistrationService) (registrationProbe, error) {
	if !validRegistrationRepairService(service) {
		return registrationProbe{}, errors.New("unsupported permission registration service")
	}
	scratch, err := os.MkdirTemp("", "mimac-permission-probe-")
	if err != nil {
		return registrationProbe{}, err
	}
	defer os.RemoveAll(scratch)
	receipt := filepath.Join(scratch, "result")
	startedAt := time.Now().Truncate(time.Millisecond).Add(-time.Millisecond)
	args := []string{"-n", "-g", "-W", "--stdout", receipt, bundle, "--args", RegistrationProbeFlag, string(service)}
	// Keep -W: it waits for the fresh probe process to exit and close its
	// stdout receipt before this read. A nonzero `open` result alone is
	// inconclusive; a launched probe can still finish writing its unique receipt.
	_ = exec.CommandContext(ctx, "/usr/bin/open", args...).Run()
	if ctx.Err() != nil {
		return registrationProbe{}, ctx.Err()
	}
	status, err := readRegistrationProbeReceipt(ctx, receipt)
	if err != nil {
		return registrationProbe{}, err
	}
	return registrationProbe{status: status, startedAt: startedAt}, nil
}

func readRegistrationProbeReceipt(ctx context.Context, receipt string) (string, error) {
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		data, err := os.ReadFile(receipt)
		if err == nil && bytes.IndexByte(data, '\n') >= 0 {
			if status, complete := completeRegistrationProbeReceipt(data); complete {
				return status, nil
			}
			return "", errors.New("fresh permission probe returned an invalid complete status")
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", errors.New("fresh permission probe receipt could not be read")
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-ticker.C:
		}
	}
}

func completeRegistrationProbeReceipt(data []byte) (string, bool) {
	switch string(data) {
	case "denied\n":
		return "denied", true
	case "granted\n":
		return "granted", true
	case "unknown\n":
		return "unknown", true
	default:
		return "", false
	}
}

func registrationBundleHash(ctx context.Context, bundle string) (string, error) {
	signed, err := exec.CommandContext(ctx, "/usr/bin/codesign", "-d", "--verbose=4", bundle).CombinedOutput()
	if err != nil {
		return "", err
	}
	hash := signedRegistrationHash.FindSubmatch(signed)
	if len(hash) != 2 {
		return "", errors.New("permission registration app has no code directory hash")
	}
	return strings.ToLower(string(hash[1])), nil
}

type registrationLogWatcher struct {
	ready     chan error
	evidence  chan RegistrationEvidence
	done      chan struct{}
	readyOnce sync.Once
	lastStale RegistrationEvidence
}

func (w *registrationLogWatcher) observeRegistrationEvidence(proof *RegistrationRepairProof, event RegistrationEvidence) bool {
	if event.Mutated || event.CurrentWrite {
		proof.invalidated.Store(true)
		return false
	}
	if !event.Stale {
		return true
	}

	// A single failed code-requirement check can be repeated by read-only TCC
	// probes. Keep the newest timestamp for that exact service/hash signature
	// in one slot; a different stale identity means the stream is ambiguous.
	// Only the stream reader writes lastStale or publishes to evidence.
	if w.lastStale.Stale {
		if !strings.EqualFold(w.lastStale.StaleCodeHash, event.StaleCodeHash) ||
			!strings.EqualFold(w.lastStale.CurrentCodeHash, event.CurrentCodeHash) {
			proof.invalidated.Store(true)
			return false
		}
		if !event.StaleAt.After(w.lastStale.StaleAt) {
			return true
		}
	}
	w.lastStale = event
	select {
	case <-w.evidence:
	default:
	}
	w.evidence <- event // The single publisher has just made room.
	return true
}

func (w *registrationLogWatcher) signalReady(err error) {
	w.readyOnce.Do(func() { w.ready <- err })
}

// evidenceAfterFreshProbe collects only matching app/service records produced
// during this fresh probe. The short grace lets unified logging deliver the
// denial message without waiting for a historical `log show` query.
func (w *registrationLogWatcher) evidenceAfterFreshProbe(ctx context.Context, since time.Time) RegistrationEvidence {
	timer := time.NewTimer(registrationStreamEvidenceGrace)
	defer timer.Stop()
	for {
		select {
		case evidence := <-w.evidence:
			if evidence.StaleAt.After(since) {
				return evidence
			}
		case <-w.done:
			return RegistrationEvidence{}
		case <-timer.C:
			return RegistrationEvidence{}
		case <-ctx.Done():
			return RegistrationEvidence{}
		}
	}
}

// startRegistrationChangeWatcher records this service's live TCC events before
// the fresh probe and keeps observing until the proof is consumed or expires.
func startRegistrationChangeWatcher(proof *RegistrationRepairProof, currentHash string) *registrationLogWatcher {
	predicate, ok := registrationStreamPredicate(proof.bundleID, proof.service)
	if !ok {
		proof.invalidated.Store(true)
		return nil
	}
	watchCtx, cancel := context.WithTimeout(context.Background(), registrationRepairProofTTL)
	cmd := exec.CommandContext(watchCtx, "/usr/bin/log", "stream", "--level", "info", "--style", "ndjson", "--predicate", predicate)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		proof.invalidated.Store(true)
		return nil
	}
	if err := cmd.Start(); err != nil {
		cancel()
		proof.invalidated.Store(true)
		return nil
	}
	watcher := &registrationLogWatcher{
		ready: make(chan error, 1), evidence: make(chan RegistrationEvidence, 1), done: make(chan struct{}),
	}
	proof.watcherCancel = cancel
	go func() {
		scanner := bufio.NewScanner(stdout)
		scanner.Buffer(make([]byte, 4096), 1024*1024)
	scan:
		for scanner.Scan() {
			line := scanner.Text()
			if strings.HasPrefix(strings.TrimSpace(line), "Filtering") {
				watcher.signalReady(nil)
				continue
			}
			at, message, ok := parseRegistrationStreamRecord(line)
			if !ok {
				continue
			}
			event := registrationEvidenceFromStreamEvent(message, proof.bundleID, proof.service, currentHash, at)
			if !watcher.observeRegistrationEvidence(proof, event) {
				cancel()
				break scan
			}
		}
		scanErr := scanner.Err()
		if scanErr != nil {
			cancel()
		}
		waitErr := cmd.Wait()
		if scanErr != nil {
			watcher.signalReady(scanErr)
		} else if watchCtx.Err() == nil && waitErr != nil {
			watcher.signalReady(waitErr)
		} else {
			watcher.signalReady(errors.New("permission log stream ended before readiness"))
		}
		invalidateRegistrationProofIfPending(proof)
		close(watcher.done)
	}()
	return watcher
}

func CanProbeOwnRegistration(service RegistrationService) bool {
	_, ok := ownRegistrationBundle(service)
	return ok
}

func registrationAppBundle() (string, error) {
	executable, err := os.Executable()
	if err != nil {
		return "", err
	}
	macOSDir := filepath.Dir(executable)
	contentsDir := filepath.Dir(macOSDir)
	bundle := filepath.Dir(contentsDir)
	if filepath.Base(macOSDir) != "MacOS" || filepath.Base(contentsDir) != "Contents" || filepath.Ext(bundle) != ".app" {
		return "", errors.New("permission registration requires a packaged app")
	}
	return filepath.Clean(bundle), nil
}
