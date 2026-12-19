// [INPUT] CoreAudio device enumeration and queue handle.
// [OUTPUT] Pinned input queue operations.
// [POS] Private CGo boundary.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
#pragma once
#include <AudioToolbox/AudioToolbox.h>
#include <stdlib.h>

typedef struct {
    AudioDeviceID id;
    UInt32 channels;
    char uid[1024], name[1024];
    const char *transport;
    Float64 rate;
} MicDevice;
OSStatus micDevices(MicDevice **list, UInt32 *count);
OSStatus micPrepare(AudioQueueRef *queue, uintptr_t handle, MicDevice *device);
OSStatus micCheck(AudioQueueRef queue, MicDevice *device);
