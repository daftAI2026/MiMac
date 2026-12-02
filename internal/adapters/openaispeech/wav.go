package openaispeech

import "encoding/binary"

func wavHeader(pcmBytes int) [44]byte {
	var header [44]byte
	u16 := binary.LittleEndian.PutUint16
	u32 := binary.LittleEndian.PutUint32
	copy(header[:4], "RIFF")
	u32(header[4:8], uint32(36+pcmBytes))
	copy(header[8:16], "WAVEfmt ")
	u32(header[16:20], 16)
	u16(header[20:22], 1) // PCM
	u16(header[22:24], 1) // mono
	u32(header[24:28], SampleRate)
	u32(header[28:32], SampleRate*2)
	u16(header[32:34], 2)
	u16(header[34:36], 16)
	copy(header[36:40], "data")
	u32(header[40:44], uint32(pcmBytes))
	return header
}
