// The recommended catalog defines model identities, pinned assets and setup
// templates used by discovery and the offline recognition settings.
package localasr

import "slices"

type Recommendation struct {
	ID        string
	Name      string
	Languages string
	Size      string
	Label     string
	Runtime   string
	SourceURL string
	Files     []ModelFile
}

var recommendations = []Recommendation{
	{
		ID: "sherpa-paraformer-zh", Name: "Paraformer 中文", Languages: "中文、英语", Size: "82 MB", Label: "中文优先",
		Runtime: "sherpa-onnx", SourceURL: "https://k2-fsa.github.io/sherpa/onnx/pretrained_models/offline-paraformer/paraformer-models.html#csukuangfj-sherpa-onnx-paraformer-zh-small-2024-03-09-chinese-english",
		Files: []ModelFile{
			{Path: "model.int8.onnx", Bytes: 81828675, SHA256: "3ef6c19369b912f7caf3cef8e545c5ccd1a33d9d7ec792a46668dc41c4b229ec"},
			{Path: "tokens.txt", Bytes: 75352, SHA256: "4b2d964e18b9cf139b473003b6698fb2ed9a2a5ec55b93daa677b28f578897aa"},
		},
	},
	{
		ID: "sherpa-sensevoice-small", Name: "SenseVoiceSmall", Languages: "中英日韩粤", Size: "240 MB", Label: "短句优先",
		Runtime: "sherpa-onnx", SourceURL: "https://huggingface.co/csukuangfj/sherpa-onnx-sense-voice-zh-en-ja-ko-yue-2024-07-17/tree/8383e9e195c9159795370bcc46613f49aeb98134",
		Files: []ModelFile{
			{Path: "model.int8.onnx", Bytes: 239233683, SHA256: "ecb4fc1f94df005d851ca3e72f966fd04bd69b2eb25025727b10c162d3df096e"},
			{Path: "tokens.txt", Bytes: 315894, SHA256: "f449eb28dc567533d7fa59be34e2abca8784f771850c78a47fb731a31429a1dc"},
		},
	},
	{
		ID: "whisper-large-v3-turbo", Name: "Whisper large-v3-turbo", Languages: "多语", Size: "574 MB", Label: "通用",
		Runtime: "whisper.cpp", SourceURL: "https://huggingface.co/ggerganov/whisper.cpp/blob/5359861c739e955e79d9a303bcbc70fb988958b1/ggml-large-v3-turbo-q5_0.bin",
		Files: []ModelFile{
			{Path: "ggml-large-v3-turbo-q5_0.bin", Bytes: 574041195, SHA256: "394221709cd5ad1f40c46e6031ca61bce88931e6e088c188294c6d5a55ffa7e2"},
		},
	},
	{
		ID: "qwen3-asr-1-7b", Name: "Qwen3-ASR 1.7B", Languages: "30 种语言", Size: "2.18 GB", Label: "多语大模型",
		Runtime: "speech.cpp", SourceURL: "https://huggingface.co/sakasegawa/Qwen3-ASR-1.7B-GGUF/blob/81e2423d24073cdeeccb5951df16accc89e075a2/Qwen3-ASR-1.7B-Q8_0.gguf",
		Files: []ModelFile{
			{Path: "Qwen3-ASR-1.7B-Q8_0.gguf", Bytes: 2176109216, SHA256: "5f219b78a1d9c3b9e97da27708b36f8a0bc1bfc1650b541c0a6dbaf87c9a62d0"},
		},
	},
}

func RecommendedModelCount() int { return len(recommendations) }

func RecommendedModel(id string) (Recommendation, bool) {
	for _, model := range recommendations {
		if model.ID == id {
			model.Files = slices.Clone(model.Files)
			return model, true
		}
	}
	return Recommendation{}, false
}

// ManifestTemplate can be saved as plugin.json after setting the loopback
// endpoint and model name to match the user's running transcription service.
func (r Recommendation) ManifestTemplate() Manifest {
	return Manifest{
		ID: r.ID, DisplayName: r.Name, Model: r.ID, SampleRate: SampleRate,
		Transport: "local_http", Endpoint: "http://127.0.0.1:8764/v1/audio/transcriptions",
		ModelFiles: slices.Clone(r.Files),
	}
}
