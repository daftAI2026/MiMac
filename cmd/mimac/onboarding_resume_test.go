package main

import (
	"os"
	"path/filepath"
	"testing"

	"mimac.local/mimac/internal/testutil"
)

func TestOnboardingUnfinishedStepSurvivesRecordRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "onboarding.json")
	testutil.NoError(t, os.WriteFile(path, []byte("{\"version\":1,\"started\":true,\"completed\":false}"), 0600))
	record, exists, err := readOnboardingRecord(path)
	if err != nil || !exists || onboardingInitialStep(record, true, permissionGuideContinuation{}) != onboardingStepDevice {
		t.Fatalf("legacy first step: %+v %t %v", record, exists, err)
	}
	next, write := onboardingRecordForStep(record, onboardingStepPermissions, true)
	if !write {
		t.Fatal("unfinished automatic journey did not save its current step")
	}
	testutil.NoError(t, writeOnboardingRecord(path, next))
	restored, _, err := readOnboardingRecord(path)
	if err != nil || onboardingInitialStep(restored, true, permissionGuideContinuation{}) != onboardingStepPermissions {
		t.Fatalf("restored wrong step: %+v %v", restored, err)
	}
	if _, write := onboardingRecordForStep(restored, onboardingStepPermissions, true); write {
		t.Fatal("unchanged step would rewrite progress")
	}
	if onboardingInitialStep(restored, false, permissionGuideContinuation{}) != onboardingStepWelcome {
		t.Fatal("explicit review did not start at its first page")
	}
}

func TestOnboardingReviewPreservesCompletedMarker(t *testing.T) {
	for from := onboardingStepWelcome; from < onboardingStepCount; from++ {
		for to := onboardingStepWelcome - 1; to <= onboardingStepCount; to++ {
			for _, automatic := range []bool{false, true} {
				for _, completed := range []bool{false, true} {
					record := onboardingRecord{Version: onboardingRecordVersion, Started: true, Completed: completed, Step: int(from)}
					next, write := onboardingRecordForStep(record, to, automatic)
					want := record
					if automatic && !completed && to >= onboardingStepWelcome && to < onboardingStepCount {
						want.Step = int(to)
					}
					if next != want || write != (want != record) {
						t.Fatalf("from=%d to=%d automatic=%t completed=%t: got %+v write=%t", from, to, automatic, completed, next, write)
					}
					if again, rewrite := onboardingRecordForStep(next, to, automatic); rewrite || again != next {
						t.Fatalf("repeating step %d changed %+v", to, next)
					}
				}
			}
		}
	}
}

func TestOnboardingInvalidStepIsNotPersisted(t *testing.T) {
	for _, step := range []int{-2, int(onboardingStepCount), 99} {
		if validOnboardingRecord(onboardingRecord{Version: onboardingRecordVersion, Started: true, Step: step}) {
			t.Fatalf("invalid step accepted: %d", step)
		}
	}
}
