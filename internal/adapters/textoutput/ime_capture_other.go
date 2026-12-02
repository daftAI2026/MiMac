//go:build !darwin

package textoutput

type IMEDictationFocus struct{}

func CaptureIMEDictationFocus(int32) (*IMEDictationFocus, error)  { return nil, ErrUnsupported }
func (*IMEDictationFocus) CheckFocus() error                      { return ErrUnsupported }
func (*IMEDictationFocus) Close() error                           { return nil }
func (*IMEDictationFocus) InsertFinal(string, bool) (bool, error) { return false, ErrUnsupported }
