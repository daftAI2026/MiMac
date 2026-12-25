//go:build darwin

// [INPUT] Running bundle, service, fresh denial and live signing evidence.
// [OUTPUT] Bounded mismatch proof or signing error, and one scoped reset receipt.
// [POS] Darwin registration checks for the host permission guide.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package permissionguide

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

var signedRegistrationHash = regexp.MustCompile(`(?m)^CDHash=([0-9a-f]{40})$`)

const dragRegistrationProofTTL = 30 * time.Second

const registrationStreamEvidenceGrace = 900 * time.Millisecond

func ownRegistrationBundle(service RegistrationService) (string, bool) {
	if !validDragRegistrationService(service) {
		return "", false
	}
	bundleID, ok := MainBundleIdentifier()
	return bundleID, ok && (bundleID == "dev.mimac.app" || bundleID == "dev.mimac.app.dev")
}

// PrepareDragRegistration runs a fresh, read-only preflight worker and captures
// the exact older/current code-hash mismatch for one service. It never writes
// TCC state. No proof is returned unless the probe is freshly denied and the
// current packaged app's signing identity matches the log evidence.
func PrepareDragRegistration(ctx context.Context, bundlePath string, service RegistrationService) (*DragRegistrationProof, error) {
	bundleID, ok := ownRegistrationBundle(service)
	if !ok {
		return nil, nil
	}
	runningBundle, err := registrationAppBundle(bundlePath)
	if err != nil {
		return nil, nil
	}
	return prepareRegistrationProof(ctx, runningBundle, bundleID, service)
}

func prepareRegistrationProof(ctx context.Context, runningBundle, bundleID string, service RegistrationService) (*DragRegistrationProof, error) {
	currentHash, err := registrationBundleHash(ctx, runningBundle)
	if err != nil {
		return nil, err
	}
	proof := &DragRegistrationProof{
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
			DiscardDragRegistrationProof(proof)
			return nil, nil
		}
	case <-ctx.Done():
		DiscardDragRegistrationProof(proof)
		return nil, ctx.Err()
	}

	probe, err := runRegistrationProbe(ctx, runningBundle, service)
	if err != nil {
		DiscardDragRegistrationProof(proof)
		return nil, err
	}
	if probe.status != "denied" {
		DiscardDragRegistrationProof(proof)
		return nil, nil
	}
	evidence := watcher.evidenceAfterFreshProbe(ctx, probe.startedAt)
	if err := ctx.Err(); err != nil {
		DiscardDragRegistrationProof(proof)
		return nil, err
	}
	if evidence.Mutated || evidence.CurrentWrite || !evidence.Stale ||
		!strings.EqualFold(evidence.CurrentCodeHash, currentHash) || evidence.StaleCodeHash == "" ||
		strings.EqualFold(evidence.StaleCodeHash, evidence.CurrentCodeHash) || proof.invalidated.Load() {
		DiscardDragRegistrationProof(proof)
		return nil, nil
	}
	proof.staleCodeHash = evidence.StaleCodeHash
	return proof, nil
}

// RepairDragRegistrationBeforeDelivery consumes one proof and resets the
// matching service only while the running process still reads it as denied.
// The live watcher remains active while the exact bundle's hash is rechecked.
func RepairDragRegistrationBeforeDelivery(ctx context.Context, proof *DragRegistrationProof, access RegistrationAccess) (bool, error) {
	if proof == nil {
		return false, nil
	}
	runningBundle, err := registrationAppBundle(proof.bundlePath)
	if err != nil {
		return false, nil
	}
	bundleID, ok := ownRegistrationBundle(proof.service)
	if !ok || bundleID != proof.bundleID || !proof.Valid(time.Now()) || access != RegistrationAccessDenied {
		return false, nil
	}
	consumed, err := proof.consumeForBundle(ctx, runningBundle, access)
	if err != nil || !consumed {
		return false, err
	}
	if err := resetOwnRegistration(ctx, proof.service); err != nil {
		return false, err
	}
	return true, nil
}

func (proof *DragRegistrationProof) consumeForBundle(ctx context.Context, runningBundle string, access RegistrationAccess) (bool, error) {
	currentHash, err := registrationBundleHash(ctx, runningBundle)
	if err != nil {
		return false, err
	}
	return strings.EqualFold(currentHash, proof.currentCodeHash) && proof.consume(time.Now(), runningBundle, proof.service, access), nil
}

// DiscardDragRegistrationProof stops its bounded watcher when a prepared drag
// is replaced or the permission guide closes without consuming it.
func DiscardDragRegistrationProof(proof *DragRegistrationProof) {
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

// Wait for the scoped system command's receipt before publishing the file URL.
// A cold process can take longer than one drag frame budget. The upper bound
// protects the drag callback if macOS stops responding; normal exit returns immediately.
func runRegistrationReset(parent context.Context, run func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(parent, 4*time.Second)
	defer cancel()
	err := run(ctx)
	if err != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

type registrationProbe struct {
	status    string
	startedAt time.Time
}

func runRegistrationProbe(ctx context.Context, bundle string, service RegistrationService) (registrationProbe, error) {
	if !validDragRegistrationService(service) {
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
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", fmt.Errorf("codesign registration bundle: %w", err)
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

func (w *registrationLogWatcher) observeRegistrationEvidence(proof *DragRegistrationProof, event RegistrationEvidence) bool {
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
func startRegistrationChangeWatcher(proof *DragRegistrationProof, currentHash string) *registrationLogWatcher {
	predicate, ok := registrationStreamPredicate(proof.bundleID, proof.service)
	if !ok {
		proof.invalidated.Store(true)
		return nil
	}
	watchCtx, cancel := context.WithTimeout(context.Background(), dragRegistrationProofTTL)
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

func registrationAppBundle(requested string) (string, error) {
	executable, err := os.Executable()
	if err != nil {
		return "", err
	}
	return registrationAppBundleAt(executable, requested)
}

// The fresh probe targets the exact running bundle by path. Other installed,
// mounted or registered copies of the same ID do not select the probe.
func registrationAppBundleAt(executable, requested string) (string, error) {
	macOSDir := filepath.Dir(executable)
	contentsDir := filepath.Dir(macOSDir)
	bundle := filepath.Dir(contentsDir)
	if filepath.Base(macOSDir) != "MacOS" || filepath.Base(contentsDir) != "Contents" || filepath.Ext(bundle) != ".app" {
		return "", errors.New("permission registration requires a packaged app")
	}
	if filepath.Clean(requested) != bundle {
		return "", errors.New("permission registration requires the running app path")
	}
	return bundle, nil
}
