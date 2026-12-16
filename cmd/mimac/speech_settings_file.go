package main

import (
	"os"
)

func saveSpeechSettingsFile(path string, data []byte) error {
	return writeAtomicFile(path, ".speech-settings-*", func(file *os.File) error {
		_, err := file.Write(append(data, '\n'))
		return err
	})
}
