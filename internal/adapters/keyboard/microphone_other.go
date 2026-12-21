//go:build !darwin

package keyboard

func nativeMicrophoneAuthorizationStatus() MicrophoneAuthorization { return Unknown }
func nativeRequestMicrophone()                                     {}
