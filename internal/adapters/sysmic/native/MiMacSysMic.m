// [INPUT] HAL default input, UID, target PCM format and a purego callback address.
// [OUTPUT] Non-running queue with three 20 ms buffers and checked callbacks.
// [POS] Native CoreAudio microphone queue and synchronous owner disposal.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
#import "MiMacSysMic.h"
#import <AVFoundation/AVFoundation.h>
#import <CoreAudio/HostTime.h>
#import <Foundation/Foundation.h>
#import <pthread.h>
#import <stdlib.h>
#import <string.h>

enum {
    MiMacSysMicTransportBuiltIn = 1,
    MiMacSysMicTransportUSB = 2,
    MiMacSysMicTransportWired = 3,
    MiMacSysMicTransportBluetooth = 4,
    MiMacSysMicTransportVirtual = 5,
    MiMacSysMicTransportUnknown = 6,
};

enum {
    MiMacSysMicCallbackSamples = 0,
    MiMacSysMicCallbackFault = 1,
};

typedef struct {
    pthread_mutex_t mutex;
    pthread_cond_t drained;
    AudioQueueRef queue;
    MiMacSysMicDevice device;
    uintptr_t context;
    MiMacSysMicCallback callback;
    uint32_t active_callbacks;
    OSStatus callback_error;
    bool started;
    bool closing;
    bool stopped;
} MiMacSysMicCapture;

static const AudioStreamBasicDescription pcm = {
    .mSampleRate = 16000,
    .mFormatID = kAudioFormatLinearPCM,
    .mFormatFlags = kLinearPCMFormatFlagIsSignedInteger | kLinearPCMFormatFlagIsPacked,
    .mBytesPerPacket = 2,
    .mFramesPerPacket = 1,
    .mBytesPerFrame = 2,
    .mChannelsPerFrame = 1,
    .mBitsPerChannel = 16,
};

static OSStatus readProperty(AudioObjectID id, AudioObjectPropertySelector selector,
                             AudioObjectPropertyScope scope, void *out, UInt32 size) {
    AudioObjectPropertyAddress address = {selector, scope, kAudioObjectPropertyElementMain};
    return AudioObjectGetPropertyData(id, &address, 0, NULL, &size, out);
}

static bool deviceString(AudioDeviceID id, AudioObjectPropertySelector selector,
                         char *buffer, size_t capacity) {
    CFStringRef value = NULL;
    if (readProperty(id, selector, kAudioObjectPropertyScopeGlobal, &value, sizeof(value)) || !value)
        return false;
    bool ok = CFStringGetCString(value, buffer, (CFIndex)capacity, kCFStringEncodingUTF8);
    CFRelease(value);
    return ok;
}

static UInt32 inputChannels(AudioDeviceID id) {
    AudioObjectPropertyAddress address = {kAudioDevicePropertyStreamConfiguration,
        kAudioObjectPropertyScopeInput, kAudioObjectPropertyElementMain};
    UInt32 size = 0;
    if (AudioObjectGetPropertyDataSize(id, &address, 0, NULL, &size) || !size) return 0;
    AudioBufferList *list = (AudioBufferList *)malloc(size);
    if (!list) return 0;
    UInt32 count = 0;
    if (!AudioObjectGetPropertyData(id, &address, 0, NULL, &size, list)) {
        for (UInt32 i = 0; i < list->mNumberBuffers; ++i)
            count += list->mBuffers[i].mNumberChannels;
    }
    free(list);
    return count;
}

static int32_t transportKind(UInt32 type) {
    switch (type) {
        case kAudioDeviceTransportTypeBuiltIn: return MiMacSysMicTransportBuiltIn;
        case kAudioDeviceTransportTypeUSB: return MiMacSysMicTransportUSB;
        case kAudioDeviceTransportTypeFireWire:
        case kAudioDeviceTransportTypeThunderbolt:
        case kAudioDeviceTransportTypePCI: return MiMacSysMicTransportWired;
        case kAudioDeviceTransportTypeBluetooth:
        case kAudioDeviceTransportTypeBluetoothLE: return MiMacSysMicTransportBluetooth;
        case kAudioDeviceTransportTypeAggregate:
        case kAudioDeviceTransportTypeAutoAggregate:
        case kAudioDeviceTransportTypeVirtual: return MiMacSysMicTransportVirtual;
        default: return MiMacSysMicTransportUnknown;
    }
}

int32_t MiMacSysMicDevices(MiMacSysMicDevice *devices, uint32_t capacity, uint32_t *count) {
    if (!count) return kAudioHardwareIllegalOperationError;
    *count = 0;
    AudioObjectPropertyAddress address = {kAudioHardwarePropertyDevices,
        kAudioObjectPropertyScopeGlobal, kAudioObjectPropertyElementMain};
    UInt32 size = 0;
    OSStatus err = AudioObjectGetPropertyDataSize(kAudioObjectSystemObject, &address, 0, NULL, &size);
    if (err || !size) return err;
    AudioDeviceID *ids = (AudioDeviceID *)malloc(size);
    if (!ids) return memFullErr;
    err = AudioObjectGetPropertyData(kAudioObjectSystemObject, &address, 0, NULL, &size, ids);
    if (err) { free(ids); return err; }
    AudioDeviceID defaultInput = kAudioObjectUnknown;
    if (devices && readProperty(kAudioObjectSystemObject, kAudioHardwarePropertyDefaultInputDevice,
                                kAudioObjectPropertyScopeGlobal, &defaultInput, sizeof(defaultInput)))
        defaultInput = kAudioObjectUnknown;
    uint32_t total = 0;
    for (UInt32 i = 0; i < size / sizeof(*ids); ++i) {
        MiMacSysMicDevice item = {.id = ids[i], .defaultInput = ids[i] == defaultInput};
        UInt32 transport = 0, alive = 0;
        if (readProperty(item.id, kAudioDevicePropertyDeviceIsAlive,
                         kAudioObjectPropertyScopeGlobal, &alive, sizeof(alive)) || !alive)
            continue;
        item.channels = inputChannels(item.id);
        if (!item.channels || !deviceString(item.id, kAudioDevicePropertyDeviceUID,
                                             item.uid, sizeof(item.uid)) ||
            readProperty(item.id, kAudioDevicePropertyTransportType,
                         kAudioObjectPropertyScopeGlobal, &transport, sizeof(transport)) ||
            readProperty(item.id, kAudioDevicePropertyNominalSampleRate,
                         kAudioObjectPropertyScopeGlobal, &item.rate, sizeof(item.rate)))
            continue;
        deviceString(item.id, kAudioObjectPropertyName, item.name, sizeof(item.name));
        item.transport = transportKind(transport);
        if (devices && total < capacity) devices[total] = item;
        ++total;
    }
    free(ids);
    *count = total;
    return devices && total > capacity ? memFullErr : noErr;
}

static OSStatus checkQueue(AudioQueueRef queue, const MiMacSysMicDevice *device) {
    CFStringRef current = NULL;
    UInt32 size = sizeof(current);
    OSStatus err = AudioQueueGetProperty(queue, kAudioQueueProperty_CurrentDevice, &current, &size);
    if (err || !current) return err ?: kAudioHardwareBadDeviceError;
    char uid[sizeof(device->uid)] = {0};
    bool sameUID = CFStringGetCString(current, uid, sizeof(uid), kCFStringEncodingUTF8) &&
                   strcmp(uid, device->uid) == 0;
    CFRelease(current);
    if (!sameUID) return kAudioHardwareBadDeviceError;
    AudioStreamBasicDescription format = {0};
    size = sizeof(format);
    err = AudioQueueGetProperty(queue, kAudioQueueProperty_StreamDescription, &format, &size);
    if (err) return err;
    if (format.mSampleRate != pcm.mSampleRate || format.mFormatID != pcm.mFormatID ||
        format.mFormatFlags != pcm.mFormatFlags || format.mChannelsPerFrame != 1 ||
        format.mBitsPerChannel != 16 || format.mBytesPerFrame != 2 ||
        format.mBytesPerPacket != 2 || format.mFramesPerPacket != 1)
        return kAudioFormatUnsupportedDataFormatError;
    UInt32 alive = 0;
    Float64 rate = 0;
    if (readProperty(device->id, kAudioDevicePropertyDeviceIsAlive,
                     kAudioObjectPropertyScopeGlobal, &alive, sizeof(alive)) ||
        !alive || inputChannels(device->id) != device->channels ||
        readProperty(device->id, kAudioDevicePropertyNominalSampleRate,
                     kAudioObjectPropertyScopeGlobal, &rate, sizeof(rate)) ||
        rate != device->rate || !(rate > 0)) return kAudioHardwareBadDeviceError;
    return noErr;
}

static void input(void *context, AudioQueueRef queue, AudioQueueBufferRef buffer,
                  const AudioTimeStamp *timestamp, UInt32 packets,
                  const AudioStreamPacketDescription *descriptions) {
    (void)packets;
    (void)descriptions;
    MiMacSysMicCapture *capture = (MiMacSysMicCapture *)context;
    if (!capture) return;
    pthread_mutex_lock(&capture->mutex);
    if (capture->closing || capture->queue != queue) {
        pthread_mutex_unlock(&capture->mutex);
        return;
    }
    ++capture->active_callbacks;
    MiMacSysMicCallback callback = capture->callback;
    uintptr_t callbackContext = capture->context;
    pthread_mutex_unlock(&capture->mutex);

    int64_t age = -1;
    if (timestamp && (timestamp->mFlags & kAudioTimeStampHostTimeValid)) {
        UInt64 now = AudioGetCurrentHostTime();
        if (now >= timestamp->mHostTime)
            age = (int64_t)AudioConvertHostTimeToNanos(now - timestamp->mHostTime);
    }
    int32_t enqueue = callback(callbackContext, MiMacSysMicCallbackSamples,
                               (const int16_t *)buffer->mAudioData,
                               buffer->mAudioDataByteSize, age, noErr);
    OSStatus enqueueError = noErr;
    pthread_mutex_lock(&capture->mutex);
    if (!capture->closing && capture->queue == queue && enqueue)
        enqueueError = AudioQueueEnqueueBuffer(queue, buffer, 0, NULL);
    if (enqueueError) capture->callback_error = enqueueError;
    pthread_mutex_unlock(&capture->mutex);

    if (enqueueError)
        callback(callbackContext, MiMacSysMicCallbackFault, NULL, 0, -1, enqueueError);

    pthread_mutex_lock(&capture->mutex);
    if (capture->active_callbacks) --capture->active_callbacks;
    if (capture->active_callbacks == 0) pthread_cond_broadcast(&capture->drained);
    pthread_mutex_unlock(&capture->mutex);
}

uintptr_t MiMacSysMicCreate(const MiMacSysMicDevice *device, uintptr_t context,
                            uintptr_t callbackAddress, int32_t *status) {
    if (status) *status = kAudioHardwareIllegalOperationError;
    if (!device || !callbackAddress) return 0;
    MiMacSysMicCapture *capture = (MiMacSysMicCapture *)calloc(1, sizeof(*capture));
    if (!capture) {
        if (status) *status = memFullErr;
        return 0;
    }
    if (pthread_mutex_init(&capture->mutex, NULL) != 0) {
        free(capture);
        if (status) *status = memFullErr;
        return 0;
    }
    if (pthread_cond_init(&capture->drained, NULL) != 0) {
        pthread_mutex_destroy(&capture->mutex);
        free(capture);
        if (status) *status = memFullErr;
        return 0;
    }
    capture->device = *device;
    capture->context = context;
    capture->callback = (MiMacSysMicCallback)callbackAddress;
    @autoreleasepool {
        if ([AVCaptureDevice authorizationStatusForMediaType:AVMediaTypeAudio] != AVAuthorizationStatusAuthorized) {
            if (status) *status = kAudioQueueErr_Permissions;
            return (uintptr_t)capture;
        }
    }
    OSStatus err = AudioQueueNewInput(&pcm, input, capture, NULL, NULL, 0, &capture->queue);
    if (err) {
        if (status) *status = err;
        return (uintptr_t)capture;
    }
    CFStringRef uid = CFStringCreateWithCString(NULL, device->uid, kCFStringEncodingUTF8);
    if (!uid) err = kAudioHardwareBadDeviceError;
    else {
        err = AudioQueueSetProperty(capture->queue, kAudioQueueProperty_CurrentDevice,
                                    &uid, sizeof(uid));
        CFRelease(uid);
    }
    if (!err) err = checkQueue(capture->queue, device);
    for (int i = 0; !err && i < 3; ++i) {
        AudioQueueBufferRef buffer = NULL;
        err = AudioQueueAllocateBuffer(capture->queue, 640, &buffer);
        if (!err) err = AudioQueueEnqueueBuffer(capture->queue, buffer, 0, NULL);
    }
    if (status) *status = err;
    return (uintptr_t)capture;
}

int32_t MiMacSysMicStart(uintptr_t handle) {
    MiMacSysMicCapture *capture = (MiMacSysMicCapture *)handle;
    if (!capture) return kAudioHardwareIllegalOperationError;
    pthread_mutex_lock(&capture->mutex);
    if (!capture->queue || capture->closing || capture->started) {
        pthread_mutex_unlock(&capture->mutex);
        return kAudioHardwareIllegalOperationError;
    }
    AudioQueueRef queue = capture->queue;
    capture->started = true;
    pthread_mutex_unlock(&capture->mutex);

    OSStatus err = AudioQueueStart(queue, NULL);
    if (err) {
        pthread_mutex_lock(&capture->mutex);
        capture->started = false;
        pthread_mutex_unlock(&capture->mutex);
    }
    return err;
}

int32_t MiMacSysMicStop(uintptr_t handle) {
    MiMacSysMicCapture *capture = (MiMacSysMicCapture *)handle;
    if (!capture) return noErr;
    pthread_mutex_lock(&capture->mutex);
    capture->closing = true;
    if (capture->stopped) {
        pthread_mutex_unlock(&capture->mutex);
        return noErr;
    }
    AudioQueueRef queue = capture->queue;
    bool started = capture->started;
    pthread_mutex_unlock(&capture->mutex);

    OSStatus err = queue && started ? AudioQueueStop(queue, true) : noErr;
    if (err) return err;

    pthread_mutex_lock(&capture->mutex);
    while (capture->active_callbacks != 0)
        pthread_cond_wait(&capture->drained, &capture->mutex);
    capture->started = false;
    capture->stopped = true;
    pthread_mutex_unlock(&capture->mutex);
    return noErr;
}

int32_t MiMacSysMicCheck(uintptr_t handle, const MiMacSysMicDevice *device) {
    MiMacSysMicCapture *capture = (MiMacSysMicCapture *)handle;
    if (!capture || !device) return kAudioHardwareIllegalOperationError;
    pthread_mutex_lock(&capture->mutex);
    AudioQueueRef queue = capture->queue;
    OSStatus err = capture->callback_error;
    bool closing = capture->closing;
    pthread_mutex_unlock(&capture->mutex);
    if (closing || !queue) return kAudioHardwareBadDeviceError;
    return err ? err : checkQueue(queue, device);
}

int32_t MiMacSysMicClose(uintptr_t handle) {
    MiMacSysMicCapture *capture = (MiMacSysMicCapture *)handle;
    if (!capture) return noErr;
    OSStatus err = MiMacSysMicStop(handle);
    if (err) return err;
    pthread_mutex_lock(&capture->mutex);
    AudioQueueRef queue = capture->queue;
    pthread_mutex_unlock(&capture->mutex);
    if (queue) {
        err = AudioQueueDispose(queue, true);
        if (err) return err;
    }
    pthread_mutex_lock(&capture->mutex);
    capture->queue = NULL;
    pthread_mutex_unlock(&capture->mutex);
    pthread_cond_destroy(&capture->drained);
    pthread_mutex_destroy(&capture->mutex);
    free(capture);
    return noErr;
}
