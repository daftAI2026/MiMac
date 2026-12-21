//go:build darwin

package keyboard

import (
	"runtime"
	"sync"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"
)

const microphoneAudioMediaType = "soun"

var microphoneNative struct {
	once sync.Once
	err  error
}

func loadMicrophoneFramework() error {
	microphoneNative.once.Do(func() {
		_, microphoneNative.err = purego.Dlopen("/System/Library/Frameworks/AVFoundation.framework/AVFoundation", purego.RTLD_NOW|purego.RTLD_LOCAL)
	})
	return microphoneNative.err
}

func microphoneMediaType() objc.ID {
	class := objc.GetClass("NSString")
	if class == 0 {
		return 0
	}
	return objc.ID(class).Send(objc.RegisterName("stringWithUTF8String:"), microphoneAudioMediaType+"\x00")
}

func withMicrophoneAutoreleasePool(run func() MicrophoneAuthorization) MicrophoneAuthorization {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if loadMicrophoneFramework() != nil {
		return Unknown
	}
	poolClass := objc.GetClass("NSAutoreleasePool")
	if poolClass == 0 {
		return Unknown
	}
	pool := objc.ID(poolClass).Send(objc.RegisterName("alloc")).Send(objc.RegisterName("init"))
	if pool == 0 {
		return Unknown
	}
	defer pool.Send(objc.RegisterName("drain"))
	return run()
}

func nativeMicrophoneAuthorizationStatus() MicrophoneAuthorization {
	return withMicrophoneAutoreleasePool(func() MicrophoneAuthorization {
		captureDevice := objc.GetClass("AVCaptureDevice")
		mediaType := microphoneMediaType()
		if captureDevice == 0 || mediaType == 0 {
			return Unknown
		}
		status := objc.Send[int](objc.ID(captureDevice), objc.RegisterName("authorizationStatusForMediaType:"), mediaType)
		switch status {
		case 0:
			return NotDetermined
		case 1:
			return Restricted
		case 2:
			return Denied
		case 3:
			return Authorized
		default:
			return Unknown
		}
	})
}

func nativeRequestMicrophone() {
	withMicrophoneAutoreleasePool(func() MicrophoneAuthorization {
		captureDevice := objc.GetClass("AVCaptureDevice")
		mediaType := microphoneMediaType()
		if captureDevice == 0 || mediaType == 0 {
			return Unknown
		}
		if objc.Send[int](objc.ID(captureDevice), objc.RegisterName("authorizationStatusForMediaType:"), mediaType) != 0 {
			return Unknown
		}
		finished := make(chan struct{})
		completion := objc.NewBlock(func(_ objc.Block, _ bool) { close(finished) })
		defer completion.Release()
		objc.ID(captureDevice).Send(objc.RegisterName("requestAccessForMediaType:completionHandler:"), mediaType, completion)
		<-finished
		return Unknown
	})
}
