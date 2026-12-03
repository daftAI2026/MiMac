// [INPUT] Upstream model artifacts and their external service contracts.
// [OUTPUT] Grouped recommendations, pinned files and loopback setup templates.
// [POS] Built-in catalog for discovery and settings. Update CLAUDE.md with the catalog contract.
package localasr

import "slices"

const (
	GroupChinese      = "中文优先"
	GroupLightweight  = "轻量"
	GroupMultilingual = "多语通用"
	GroupHighAccuracy = "高精度"
)

type Recommendation struct {
	ID        string
	Group     string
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
		ID: "sherpa-paraformer-zh", Group: GroupChinese, Name: "Paraformer 中文", Languages: "中文、英语", Size: "82 MB", Label: "中文优先",
		Runtime: "sherpa-onnx", SourceURL: "https://k2-fsa.github.io/sherpa/onnx/pretrained_models/offline-paraformer/paraformer-models.html#csukuangfj-sherpa-onnx-paraformer-zh-small-2024-03-09-chinese-english",
		Files: []ModelFile{
			{Path: "model.int8.onnx", Bytes: 81828675, SHA256: "3ef6c19369b912f7caf3cef8e545c5ccd1a33d9d7ec792a46668dc41c4b229ec"},
			{Path: "tokens.txt", Bytes: 75352, SHA256: "4b2d964e18b9cf139b473003b6698fb2ed9a2a5ec55b93daa677b28f578897aa"},
		},
	},
	{
		ID: "sherpa-sensevoice-small", Group: GroupChinese, Name: "SenseVoiceSmall", Languages: "中英日韩粤", Size: "240 MB", Label: "短句优先",
		Runtime: "sherpa-onnx", SourceURL: "https://huggingface.co/csukuangfj/sherpa-onnx-sense-voice-zh-en-ja-ko-yue-2024-07-17/tree/8383e9e195c9159795370bcc46613f49aeb98134",
		Files: []ModelFile{
			{Path: "model.int8.onnx", Bytes: 239233683, SHA256: "ecb4fc1f94df005d851ca3e72f966fd04bd69b2eb25025727b10c162d3df096e"},
			{Path: "tokens.txt", Bytes: 315894, SHA256: "f449eb28dc567533d7fa59be34e2abca8784f771850c78a47fb731a31429a1dc"},
		},
	},
	{
		ID: "sherpa-firered-asr2-ctc", Group: GroupChinese, Name: "FireRedASR2 CTC", Languages: "中文、英语", Size: "776 MB", Label: "含中文方言，INT8",
		Runtime: "sherpa-onnx", SourceURL: "https://k2-fsa.github.io/sherpa/onnx/FireRedAsr/pretrained.html#sherpa-onnx-fire-red-asr2-ctc-zh-en-int8-2026-02-25-v2-ctc-chinese-english-20",
		Files: []ModelFile{
			{Path: "model.int8.onnx", Bytes: 775861420, SHA256: "ca3dbabd82170110cc0b343c2890866d449984bc9cd92b9a18371ff80a81bb99"},
			{Path: "tokens.txt", Bytes: 79172, SHA256: "1bc613de2112d257e61a349c3e72d1b1a9cf19c33d3ca954197ad2171e5ea07b"},
		},
	},
	{
		ID: "whisper-tiny", Group: GroupLightweight, Name: "Whisper tiny", Languages: "多语", Size: "32 MB", Label: "轻量，Q5_1",
		Runtime: "whisper.cpp", SourceURL: "https://huggingface.co/ggerganov/whisper.cpp/blob/5359861c739e955e79d9a303bcbc70fb988958b1/ggml-tiny-q5_1.bin",
		Files: []ModelFile{
			{Path: "ggml-tiny-q5_1.bin", Bytes: 32152673, SHA256: "818710568da3ca15689e31a743197b520007872ff9576237bda97bd1b469c3d7"},
		},
	},
	{
		ID: "whisper-base", Group: GroupLightweight, Name: "Whisper base", Languages: "多语", Size: "60 MB", Label: "轻量，Q5_1",
		Runtime: "whisper.cpp", SourceURL: "https://huggingface.co/ggerganov/whisper.cpp/blob/5359861c739e955e79d9a303bcbc70fb988958b1/ggml-base-q5_1.bin",
		Files: []ModelFile{
			{Path: "ggml-base-q5_1.bin", Bytes: 59707625, SHA256: "422f1ae452ade6f30a004d7e5c6a43195e4433bc370bf23fac9cc591f01a8898"},
		},
	},
	{
		ID: "whisper-small", Group: GroupMultilingual, Name: "Whisper small", Languages: "多语", Size: "190 MB", Label: "均衡，Q5_1",
		Runtime: "whisper.cpp", SourceURL: "https://huggingface.co/ggerganov/whisper.cpp/blob/5359861c739e955e79d9a303bcbc70fb988958b1/ggml-small-q5_1.bin",
		Files: []ModelFile{
			{Path: "ggml-small-q5_1.bin", Bytes: 190085487, SHA256: "ae85e4a935d7a567bd102fe55afc16bb595bdb618e11b2fc7591bc08120411bb"},
		},
	},
	{
		ID: "whisper-large-v3-turbo", Group: GroupMultilingual, Name: "Whisper large-v3-turbo", Languages: "多语", Size: "574 MB", Label: "通用",
		Runtime: "whisper.cpp", SourceURL: "https://huggingface.co/ggerganov/whisper.cpp/blob/5359861c739e955e79d9a303bcbc70fb988958b1/ggml-large-v3-turbo-q5_0.bin",
		Files: []ModelFile{
			{Path: "ggml-large-v3-turbo-q5_0.bin", Bytes: 574041195, SHA256: "394221709cd5ad1f40c46e6031ca61bce88931e6e088c188294c6d5a55ffa7e2"},
		},
	},
	{
		ID: "sherpa-parakeet-tdt-v3", Group: GroupMultilingual, Name: "Parakeet TDT 0.6B v3", Languages: "25 种欧洲语言", Size: "671 MB", Label: "INT8",
		Runtime: "sherpa-onnx", SourceURL: "https://huggingface.co/csukuangfj/sherpa-onnx-nemo-parakeet-tdt-0.6b-v3-int8/tree/ed5d745623472f97cfc2e6c2916ee248798fc5a8",
		Files: []ModelFile{
			{Path: "encoder.int8.onnx", Bytes: 652282294, SHA256: "1afbe69c1ffdabee94755f42e4daf1d93549131a3da11356bda84fcef0f2c479"},
			{Path: "decoder.int8.onnx", Bytes: 11845274, SHA256: "0222a86147299d4dee90edf95b6d13827edb42ad8b7c9cf0b2582f030937c0b5"},
			{Path: "joiner.int8.onnx", Bytes: 6355277, SHA256: "cbd02f3696e9944970111fb439d9c3fd365a80374565f13f2b9c7007d253fc98"},
			{Path: "tokens.txt", Bytes: 93939, SHA256: "d58544679ea4bc6ac563d1f545eb7d474bd6cfa467f0a6e2c1dc1c7d37e3c35d"},
		},
	},
	{
		ID: "whisper-large-v3", Group: GroupHighAccuracy, Name: "Whisper large-v3", Languages: "多语", Size: "1.08 GB", Label: "高精度，Q5_0",
		Runtime: "whisper.cpp", SourceURL: "https://huggingface.co/ggerganov/whisper.cpp/blob/5359861c739e955e79d9a303bcbc70fb988958b1/ggml-large-v3-q5_0.bin",
		Files: []ModelFile{
			{Path: "ggml-large-v3-q5_0.bin", Bytes: 1081140203, SHA256: "d75795ecff3f83b5faa89d1900604ad8c780abd5739fae406de19f23ecd98ad1"},
		},
	},
	{
		ID: "qwen3-asr-1-7b", Group: GroupHighAccuracy, Name: "Qwen3-ASR 1.7B", Languages: "30 种语言", Size: "2.18 GB", Label: "多语大模型",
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

// ServiceHint describes how the external server selects the installed weights.
func (r Recommendation) ServiceHint() string {
	switch r.Runtime {
	case "whisper.cpp":
		return "whisper-server 用 --inference-path /v1/audio/transcriptions，model 保留默认值"
	case "speech.cpp":
		return "speech serve 加载此 GGUF，model 填写服务中的模型名"
	default:
		return "在兼容转写服务中加载此模型，model 填写服务配置的模型名"
	}
}
