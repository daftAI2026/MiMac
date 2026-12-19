// [INPUT] HAL input UID, target PCM format and a Go handle.
// [OUTPUT] Non-running queue with three 20 ms buffers and checked callbacks.
// [POS] Native microphone preparation and device verification.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
#import "queue.h"
#import <AVFoundation/AVFoundation.h>
#import <CoreAudio/HostTime.h>
#import "_cgo_export.h"

static OSStatus readProperty(AudioObjectID id, AudioObjectPropertySelector sel,
                             AudioObjectPropertyScope scope, void *out, UInt32 size) {
    AudioObjectPropertyAddress addr = {sel, scope, kAudioObjectPropertyElementMain};
    return AudioObjectGetPropertyData(id, &addr, 0, NULL, &size, out);
}

static bool deviceString(AudioDeviceID id, AudioObjectPropertySelector sel, char *buf, size_t n) {
    CFStringRef value = NULL;
    if (readProperty(id, sel, kAudioObjectPropertyScopeGlobal, &value, sizeof(value)) || !value)
        return false;
    bool ok = CFStringGetCString(value, buf, n, kCFStringEncodingUTF8);
    CFRelease(value);
    return ok;
}

static UInt32 channels(AudioDeviceID id) {
    AudioObjectPropertyAddress addr = {kAudioDevicePropertyStreamConfiguration,
        kAudioObjectPropertyScopeInput, kAudioObjectPropertyElementMain};
    UInt32 size = 0, count = 0;
    if (AudioObjectGetPropertyDataSize(id, &addr, 0, NULL, &size) || !size) return 0;
    AudioBufferList *list = malloc(size);
    if (!list) return 0;
    if (!AudioObjectGetPropertyData(id, &addr, 0, NULL, &size, list)) {
        for (UInt32 i = 0; i < list->mNumberBuffers; ++i)
            count += list->mBuffers[i].mNumberChannels;
    }
    free(list);
    return count;
}

static const char *transportName(UInt32 type) {
    switch (type) {
        case kAudioDeviceTransportTypeBuiltIn: return "built-in";
        case kAudioDeviceTransportTypeUSB: return "usb";
        case kAudioDeviceTransportTypeFireWire:
        case kAudioDeviceTransportTypeThunderbolt:
        case kAudioDeviceTransportTypePCI: return "wired";
        case kAudioDeviceTransportTypeBluetooth:
        case kAudioDeviceTransportTypeBluetoothLE: return "bluetooth";
        case kAudioDeviceTransportTypeAggregate:
        case kAudioDeviceTransportTypeAutoAggregate:
        case kAudioDeviceTransportTypeVirtual: return "virtual";
        default: return "unknown";
    }
}

OSStatus micDevices(MicDevice **out, UInt32 *count) {
    AudioObjectPropertyAddress addr = {kAudioHardwarePropertyDevices,
        kAudioObjectPropertyScopeGlobal, kAudioObjectPropertyElementMain};
    UInt32 size = 0;
    OSStatus err = AudioObjectGetPropertyDataSize(kAudioObjectSystemObject, &addr, 0, NULL, &size);
    if (err || !size) return err;
    AudioDeviceID *ids = malloc(size);
    if (!ids) return memFullErr;
    err = AudioObjectGetPropertyData(kAudioObjectSystemObject, &addr, 0, NULL, &size, ids);
    if (err) { free(ids); return err; }
    *out = calloc(size / sizeof(*ids), sizeof(MicDevice));
    if (!*out) { free(ids); return memFullErr; }
    for (UInt32 i = 0; i < size / sizeof(*ids); ++i) {
        MicDevice d = {.id = ids[i]};
        UInt32 type = 0;
        d.channels = channels(d.id);
        if (!d.channels || !deviceString(d.id, kAudioDevicePropertyDeviceUID, d.uid, sizeof(d.uid)) ||
            readProperty(d.id, kAudioDevicePropertyTransportType, kAudioObjectPropertyScopeGlobal, &type, sizeof(type)) ||
            readProperty(d.id, kAudioDevicePropertyNominalSampleRate, kAudioObjectPropertyScopeGlobal, &d.rate, sizeof(d.rate))) continue;
        deviceString(d.id, kAudioObjectPropertyName, d.name, sizeof(d.name));
        d.transport = transportName(type);
        (*out)[(*count)++] = d;
    }
    free(ids);
    return noErr;
}

static void input(void *ctx, AudioQueueRef q, AudioQueueBufferRef buf,
                  const AudioTimeStamp *ts, UInt32 packets, const AudioStreamPacketDescription *desc) {
    int64_t age = -1;
    if (ts && (ts->mFlags & kAudioTimeStampHostTimeValid)) {
        UInt64 now = AudioGetCurrentHostTime();
        if (now >= ts->mHostTime) age = AudioConvertHostTimeToNanos(now - ts->mHostTime);
    }
    if (micReceive((uintptr_t)ctx, buf->mAudioData, buf->mAudioDataByteSize, age)) {
        OSStatus err = AudioQueueEnqueueBuffer(q, buf, 0, NULL);
        if (err) micFault((uintptr_t)ctx, err);
    }
}

static const AudioStreamBasicDescription pcm = {
    .mSampleRate = 16000, .mFormatID = kAudioFormatLinearPCM,
    .mFormatFlags = kLinearPCMFormatFlagIsSignedInteger | kLinearPCMFormatFlagIsPacked,
    .mBytesPerPacket = 2, .mFramesPerPacket = 1, .mBytesPerFrame = 2,
    .mChannelsPerFrame = 1, .mBitsPerChannel = 16
};

OSStatus micCheck(AudioQueueRef q, MicDevice *device) {
    CFStringRef current = NULL;
    UInt32 size = sizeof(current);
    OSStatus err = AudioQueueGetProperty(q, kAudioQueueProperty_CurrentDevice, &current, &size);
    if (err || !current) return err ?: kAudioHardwareBadDeviceError;
    char uid[sizeof(device->uid)];
    bool ok = CFStringGetCString(current, uid, sizeof(uid), kCFStringEncodingUTF8);
    CFRelease(current);
    if (!ok || strcmp(uid, device->uid)) return kAudioHardwareBadDeviceError;
    AudioStreamBasicDescription f = {0};
    size = sizeof(f);
    err = AudioQueueGetProperty(q, kAudioQueueProperty_StreamDescription, &f, &size);
    if (err) return err;
    if (f.mSampleRate != pcm.mSampleRate || f.mFormatID != pcm.mFormatID ||
        f.mFormatFlags != pcm.mFormatFlags || f.mChannelsPerFrame != 1 ||
        f.mBitsPerChannel != 16 || f.mBytesPerFrame != 2 || f.mBytesPerPacket != 2 ||
        f.mFramesPerPacket != 1) return kAudioFormatUnsupportedDataFormatError;
    UInt32 alive = 0;
    Float64 rate = 0;
    if (readProperty(device->id, kAudioDevicePropertyDeviceIsAlive, kAudioObjectPropertyScopeGlobal, &alive, sizeof(alive)) ||
        !alive || channels(device->id) != device->channels ||
        readProperty(device->id, kAudioDevicePropertyNominalSampleRate, kAudioObjectPropertyScopeGlobal, &rate, sizeof(rate)) ||
        rate != device->rate || !(rate > 0)) return kAudioHardwareBadDeviceError;
    return noErr;
}

OSStatus micPrepare(AudioQueueRef *out, uintptr_t handle, MicDevice *device) {
    @autoreleasepool {
        if ([AVCaptureDevice authorizationStatusForMediaType:AVMediaTypeAudio] != AVAuthorizationStatusAuthorized)
            return kAudioQueueErr_Permissions;
    }
    OSStatus err = AudioQueueNewInput(&pcm, input, (void *)handle, NULL, NULL, 0, out);
    if (err) return err;
    CFStringRef uid = CFStringCreateWithCString(NULL, device->uid, kCFStringEncodingUTF8);
    if (!uid) return kAudioHardwareBadDeviceError;
    err = AudioQueueSetProperty(*out, kAudioQueueProperty_CurrentDevice, &uid, sizeof(uid));
    CFRelease(uid);
    if (err) return err;
    if ((err = micCheck(*out, device))) return err;
    for (int i = 0; i < 3; ++i) {
        AudioQueueBufferRef buf;
        if ((err = AudioQueueAllocateBuffer(*out, 640, &buf))) return err;
        if ((err = AudioQueueEnqueueBuffer(*out, buf, 0, NULL))) return err;
    }
    return noErr;
}
