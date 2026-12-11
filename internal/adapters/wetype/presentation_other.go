//go:build !darwin

package wetype

func captureRecordingBarBaselineNative(int32, string) *RecordingBarBaseline { return nil }

func captureRecordingBarVisibilityBaselineNative(int32, string) *RecordingBarVisibilityBaseline {
	return nil
}

func captureRecordingBarPromptBaselineNative(int32, string) *RecordingBarPromptBaseline { return nil }
