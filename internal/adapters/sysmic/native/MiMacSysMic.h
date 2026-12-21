// [INPUT] CoreAudio device metadata including default input and callback identifiers.
// [OUTPUT] Stable C ABI for native microphone queue ownership.
// [POS] Shared header for the MiMac native microphone bridge.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
#pragma once

#include <AudioToolbox/AudioToolbox.h>
#include <stdint.h>

typedef struct {
    uint32_t id;
    uint32_t channels;
    char uid[1024];
    char name[1024];
    int32_t transport;
    int32_t defaultInput;
    double rate;
} MiMacSysMicDevice;

typedef int32_t (*MiMacSysMicCallback)(uintptr_t context, int32_t kind,
                                       const int16_t *samples, uint32_t byte_count,
                                       int64_t age_ns, int32_t status);

int32_t MiMacSysMicDevices(MiMacSysMicDevice *devices, uint32_t capacity, uint32_t *count);
uintptr_t MiMacSysMicCreate(const MiMacSysMicDevice *device, uintptr_t context,
                            uintptr_t callback_address, int32_t *status);
int32_t MiMacSysMicStart(uintptr_t capture);
int32_t MiMacSysMicStop(uintptr_t capture);
int32_t MiMacSysMicCheck(uintptr_t capture, const MiMacSysMicDevice *device);
int32_t MiMacSysMicClose(uintptr_t capture);
