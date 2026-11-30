package audiosession

import (
	"sync"

	"mimac.local/mimac/internal/bridge"
)

const maxReceiverPCMHistoryBytes = 16 << 20

type PCMHistoryStatus string

const (
	PCMHistoryComplete         PCMHistoryStatus = "complete"
	PCMHistoryOverflow         PCMHistoryStatus = "overflow"
	PCMHistorySourceIncomplete PCMHistoryStatus = "source_incomplete"
)

// ReceiverPCM carries the source audio retained after a confirmed early
// receiver stop. It is in-memory data owned by the terminal Completion; it is
// never written to logs or persisted by Runtime.
type ReceiverPCM struct {
	Token      bridge.SessionToken
	SampleRate int
	Status     PCMHistoryStatus
	Samples    []int16
}

// pcmHistory retains source samples only for resources that opt in to
// RecoverableReceiverStop. Capacity grows with captured audio and is capped at
// 16 MiB of int16 PCM per session.
type pcmHistory struct {
	mu       sync.Mutex
	max      int
	samples  []int16
	overflow bool
	released bool
}

func newPCMHistory() *pcmHistory {
	return &pcmHistory{max: maxReceiverPCMHistoryBytes / 2}
}

func (h *pcmHistory) append(samples []int16) {
	if h == nil || len(samples) == 0 {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.released || h.overflow {
		return
	}
	if len(samples) > h.max-len(h.samples) {
		clear(h.samples)
		h.samples = nil
		h.overflow = true
		return
	}
	need := len(h.samples) + len(samples)
	if need > cap(h.samples) {
		capacity := max(need, max(1024, cap(h.samples)*2))
		capacity = min(capacity, h.max)
		grown := make([]int16, len(h.samples), capacity)
		copy(grown, h.samples)
		clear(h.samples)
		h.samples = grown
	}
	h.samples = h.samples[:need]
	copy(h.samples[need-len(samples):], samples)
}

// take transfers complete samples to the caller. In every other state it
// clears the retained audio and reports metadata only.
func (h *pcmHistory) take(token bridge.SessionToken, sampleRate int, complete bool) *ReceiverPCM {
	if h == nil {
		return &ReceiverPCM{Token: token, SampleRate: sampleRate, Status: PCMHistorySourceIncomplete}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	status := PCMHistorySourceIncomplete
	var samples []int16
	if h.overflow {
		status = PCMHistoryOverflow
	} else if complete {
		status = PCMHistoryComplete
		samples = h.samples
		h.samples = nil // Ownership of the backing array transfers to Completion.
	} else {
		clear(h.samples)
		h.samples = nil
	}
	h.released = true
	return &ReceiverPCM{Token: token, SampleRate: sampleRate, Status: status, Samples: samples}
}

func (h *pcmHistory) clear() {
	if h == nil {
		return
	}
	h.mu.Lock()
	clear(h.samples)
	h.samples = nil
	h.released = true
	h.mu.Unlock()
}
