// [INPUT] Upstream model artifacts and bundled runtime compatibility.
// [OUTPUT] Grouped recommendations, pinned files and managed or legacy manifests.
// [POS] Built-in catalog for discovery and settings. Update CLAUDE.md with the catalog contract.
package localasr

import "slices"

const (
	FamilyQwen     = "Qwen3-ASR"
	FamilyWhisper  = "Whisper"
	FamilyParakeet = "Parakeet"
	FamilyOther    = "其他模型"
)

type Recommendation struct {
	ID             string
	Family         string
	Name           string
	Languages      string
	Size           string
	Use            string
	RecommendedFor string
	Runtime        string
	SourceURL      string
	Files          []ModelFile
	// A newly listed ID can already belong to a custom import. Its pinned
	// catalog contract applies to manifests that declare the catalog files.
	RequirePinnedManifest bool
}

var recommendations = []Recommendation{
	{
		ID: "sherpa-paraformer-zh", Family: FamilyOther, Name: "Paraformer 中文", Languages: "中文、英语", Size: "82 MB", Use: "小体积，中文短句",
		Runtime: "sherpa-onnx", SourceURL: "https://k2-fsa.github.io/sherpa/onnx/pretrained_models/offline-paraformer/paraformer-models.html#csukuangfj-sherpa-onnx-paraformer-zh-small-2024-03-09-chinese-english",
		Files: []ModelFile{
			{Path: "model.int8.onnx", Bytes: 81828675, SHA256: "3ef6c19369b912f7caf3cef8e545c5ccd1a33d9d7ec792a46668dc41c4b229ec", DownloadURL: "https://huggingface.co/csukuangfj/sherpa-onnx-paraformer-zh-small-2024-03-09/resolve/63ddc3cd0f2810b68289a7b3876e62ef5d53d6df/model.int8.onnx"},
			{Path: "tokens.txt", Bytes: 75352, SHA256: "4b2d964e18b9cf139b473003b6698fb2ed9a2a5ec55b93daa677b28f578897aa", DownloadURL: "https://huggingface.co/csukuangfj/sherpa-onnx-paraformer-zh-small-2024-03-09/resolve/63ddc3cd0f2810b68289a7b3876e62ef5d53d6df/tokens.txt"},
		},
	},
	{
		ID: "sherpa-sensevoice-small", Family: FamilyOther, Name: "SenseVoiceSmall", Languages: "中英日韩粤", Size: "240 MB", Use: "东亚语种短句",
		Runtime: "sherpa-onnx", SourceURL: "https://huggingface.co/csukuangfj/sherpa-onnx-sense-voice-zh-en-ja-ko-yue-2024-07-17/tree/8383e9e195c9159795370bcc46613f49aeb98134",
		Files: []ModelFile{
			{Path: "model.int8.onnx", Bytes: 239233683, SHA256: "ecb4fc1f94df005d851ca3e72f966fd04bd69b2eb25025727b10c162d3df096e", DownloadURL: "https://huggingface.co/csukuangfj/sherpa-onnx-sense-voice-zh-en-ja-ko-yue-2024-07-17/resolve/8383e9e195c9159795370bcc46613f49aeb98134/model.int8.onnx"},
			{Path: "tokens.txt", Bytes: 315894, SHA256: "f449eb28dc567533d7fa59be34e2abca8784f771850c78a47fb731a31429a1dc", DownloadURL: "https://huggingface.co/csukuangfj/sherpa-onnx-sense-voice-zh-en-ja-ko-yue-2024-07-17/resolve/8383e9e195c9159795370bcc46613f49aeb98134/tokens.txt"},
		},
	},
	{
		ID: "sherpa-firered-asr2-ctc", Family: FamilyOther, Name: "FireRedASR2 CTC", Languages: "中文、英语", Size: "776 MB", Use: "中文方言，INT8",
		RecommendedFor: "常用中文方言，或一句里会夹英文，可以先试这款。",
		Runtime:        "sherpa-onnx", SourceURL: "https://k2-fsa.github.io/sherpa/onnx/FireRedAsr/pretrained.html#sherpa-onnx-fire-red-asr2-ctc-zh-en-int8-2026-02-25-v2-ctc-chinese-english-20",
		Files: []ModelFile{
			{Path: "model.int8.onnx", Bytes: 775861420, SHA256: "ca3dbabd82170110cc0b343c2890866d449984bc9cd92b9a18371ff80a81bb99", DownloadURL: "https://huggingface.co/csukuangfj2/sherpa-onnx-fire-red-asr2-ctc-zh_en-int8-2026-02-25/resolve/423be1acfdc5d8aaa5a485fb6263fe4ea8570b06/model.int8.onnx"},
			{Path: "tokens.txt", Bytes: 79172, SHA256: "1bc613de2112d257e61a349c3e72d1b1a9cf19c33d3ca954197ad2171e5ea07b", DownloadURL: "https://huggingface.co/csukuangfj2/sherpa-onnx-fire-red-asr2-ctc-zh_en-int8-2026-02-25/resolve/423be1acfdc5d8aaa5a485fb6263fe4ea8570b06/tokens.txt"},
		},
	},
	{
		ID: "whisper-tiny", Family: FamilyWhisper, Name: "Whisper tiny", Languages: "多语", Size: "32 MB", Use: "节省空间，Q5_1",
		Runtime: "whisper.cpp", SourceURL: "https://huggingface.co/ggerganov/whisper.cpp/blob/5359861c739e955e79d9a303bcbc70fb988958b1/ggml-tiny-q5_1.bin",
		Files: []ModelFile{
			{Path: "ggml-tiny-q5_1.bin", Bytes: 32152673, SHA256: "818710568da3ca15689e31a743197b520007872ff9576237bda97bd1b469c3d7", DownloadURL: "https://huggingface.co/ggerganov/whisper.cpp/resolve/5359861c739e955e79d9a303bcbc70fb988958b1/ggml-tiny-q5_1.bin"},
		},
	},
	{
		ID: "whisper-base", Family: FamilyWhisper, Name: "Whisper base", Languages: "多语", Size: "60 MB", Use: "节省空间，Q5_1",
		Runtime: "whisper.cpp", SourceURL: "https://huggingface.co/ggerganov/whisper.cpp/blob/5359861c739e955e79d9a303bcbc70fb988958b1/ggml-base-q5_1.bin",
		Files: []ModelFile{
			{Path: "ggml-base-q5_1.bin", Bytes: 59707625, SHA256: "422f1ae452ade6f30a004d7e5c6a43195e4433bc370bf23fac9cc591f01a8898", DownloadURL: "https://huggingface.co/ggerganov/whisper.cpp/resolve/5359861c739e955e79d9a303bcbc70fb988958b1/ggml-base-q5_1.bin"},
		},
	},
	{
		ID: "whisper-small", Family: FamilyWhisper, Name: "Whisper small", Languages: "多语", Size: "190 MB", Use: "多语日常，Q5_1",
		Runtime: "whisper.cpp", SourceURL: "https://huggingface.co/ggerganov/whisper.cpp/blob/5359861c739e955e79d9a303bcbc70fb988958b1/ggml-small-q5_1.bin",
		Files: []ModelFile{
			{Path: "ggml-small-q5_1.bin", Bytes: 190085487, SHA256: "ae85e4a935d7a567bd102fe55afc16bb595bdb618e11b2fc7591bc08120411bb", DownloadURL: "https://huggingface.co/ggerganov/whisper.cpp/resolve/5359861c739e955e79d9a303bcbc70fb988958b1/ggml-small-q5_1.bin"},
		},
	},
	{
		ID: "whisper-medium", Family: FamilyWhisper, Name: "Whisper medium", Languages: "多语", Size: "539 MB", Use: "中等规模，Q5_0",
		RecommendedFor: "常用多种语言，想在识别速度和准确度之间取个折中。",
		Runtime:        "whisper.cpp", SourceURL: "https://huggingface.co/ggerganov/whisper.cpp/blob/5359861c739e955e79d9a303bcbc70fb988958b1/ggml-medium-q5_0.bin",
		RequirePinnedManifest: true,
		Files: []ModelFile{
			{Path: "ggml-medium-q5_0.bin", Bytes: 539212467, SHA256: "19fea4b380c3a618ec4723c3eef2eb785ffba0d0538cf43f8f235e7b3b34220f", DownloadURL: "https://huggingface.co/ggerganov/whisper.cpp/resolve/5359861c739e955e79d9a303bcbc70fb988958b1/ggml-medium-q5_0.bin"},
		},
	},
	{
		ID: "whisper-large-v3-turbo", Family: FamilyWhisper, Name: "Whisper large-v3-turbo", Languages: "多语", Size: "574 MB", Use: "快速大档，Q5_0",
		Runtime: "whisper.cpp", SourceURL: "https://huggingface.co/ggerganov/whisper.cpp/blob/5359861c739e955e79d9a303bcbc70fb988958b1/ggml-large-v3-turbo-q5_0.bin",
		Files: []ModelFile{
			{Path: "ggml-large-v3-turbo-q5_0.bin", Bytes: 574041195, SHA256: "394221709cd5ad1f40c46e6031ca61bce88931e6e088c188294c6d5a55ffa7e2", DownloadURL: "https://huggingface.co/ggerganov/whisper.cpp/resolve/5359861c739e955e79d9a303bcbc70fb988958b1/ggml-large-v3-turbo-q5_0.bin"},
		},
	},
	{
		ID: "sherpa-parakeet-tdt-v3", Family: FamilyParakeet, Name: "Parakeet TDT 0.6B v3", Languages: "25 种欧洲语言", Size: "671 MB", Use: "欧洲多语，INT8",
		RecommendedFor: "常用英语，也需要听写法语、德语等欧洲语言。",
		Runtime:        "sherpa-onnx", SourceURL: "https://huggingface.co/csukuangfj/sherpa-onnx-nemo-parakeet-tdt-0.6b-v3-int8/tree/ed5d745623472f97cfc2e6c2916ee248798fc5a8",
		Files: []ModelFile{
			{Path: "encoder.int8.onnx", Bytes: 652282294, SHA256: "1afbe69c1ffdabee94755f42e4daf1d93549131a3da11356bda84fcef0f2c479", DownloadURL: "https://huggingface.co/csukuangfj/sherpa-onnx-nemo-parakeet-tdt-0.6b-v3-int8/resolve/ed5d745623472f97cfc2e6c2916ee248798fc5a8/encoder.int8.onnx"},
			{Path: "decoder.int8.onnx", Bytes: 11845274, SHA256: "0222a86147299d4dee90edf95b6d13827edb42ad8b7c9cf0b2582f030937c0b5", DownloadURL: "https://huggingface.co/csukuangfj/sherpa-onnx-nemo-parakeet-tdt-0.6b-v3-int8/resolve/ed5d745623472f97cfc2e6c2916ee248798fc5a8/decoder.int8.onnx"},
			{Path: "joiner.int8.onnx", Bytes: 6355277, SHA256: "cbd02f3696e9944970111fb439d9c3fd365a80374565f13f2b9c7007d253fc98", DownloadURL: "https://huggingface.co/csukuangfj/sherpa-onnx-nemo-parakeet-tdt-0.6b-v3-int8/resolve/ed5d745623472f97cfc2e6c2916ee248798fc5a8/joiner.int8.onnx"},
			{Path: "tokens.txt", Bytes: 93939, SHA256: "d58544679ea4bc6ac563d1f545eb7d474bd6cfa467f0a6e2c1dc1c7d37e3c35d", DownloadURL: "https://huggingface.co/csukuangfj/sherpa-onnx-nemo-parakeet-tdt-0.6b-v3-int8/resolve/ed5d745623472f97cfc2e6c2916ee248798fc5a8/tokens.txt"},
		},
	},
	{
		ID: "whisper-large-v3", Family: FamilyWhisper, Name: "Whisper large-v3", Languages: "多语", Size: "1.08 GB", Use: "精度优先，Q5_0",
		Runtime: "whisper.cpp", SourceURL: "https://huggingface.co/ggerganov/whisper.cpp/blob/5359861c739e955e79d9a303bcbc70fb988958b1/ggml-large-v3-q5_0.bin",
		Files: []ModelFile{
			{Path: "ggml-large-v3-q5_0.bin", Bytes: 1081140203, SHA256: "d75795ecff3f83b5faa89d1900604ad8c780abd5739fae406de19f23ecd98ad1", DownloadURL: "https://huggingface.co/ggerganov/whisper.cpp/resolve/5359861c739e955e79d9a303bcbc70fb988958b1/ggml-large-v3-q5_0.bin"},
		},
	},
	{
		ID: "qwen3-asr-0-6b", Family: FamilyQwen, Name: "Qwen3-ASR 0.6B", Languages: "30 种语言，含中文、英语和粤语", Size: "842 MB", Use: "系列小档，Q8_0",
		RecommendedFor: "常用普通话或粤语，想先试占用空间较少的千问模型。",
		Runtime:        "speech.cpp", SourceURL: "https://huggingface.co/sakasegawa/Qwen3-ASR-0.6B-GGUF/blob/e6744a19008a6296a361d58868077101e85d210b/Qwen3-ASR-0.6B-Q8_0.gguf",
		RequirePinnedManifest: true,
		Files: []ModelFile{
			{Path: "Qwen3-ASR-0.6B-Q8_0.gguf", Bytes: 841502336, SHA256: "416e10c15b4a3d9002bd337d18fc450233fdf68502b6e10d1379d2789838afd0", DownloadURL: "https://huggingface.co/sakasegawa/Qwen3-ASR-0.6B-GGUF/resolve/e6744a19008a6296a361d58868077101e85d210b/Qwen3-ASR-0.6B-Q8_0.gguf"},
		},
	},
	{
		ID: "qwen3-asr-1-7b", Family: FamilyQwen, Name: "Qwen3-ASR 1.7B", Languages: "30 种语言，含中文、英语和粤语", Size: "2.18 GB", Use: "系列大档，Q8_0",
		Runtime: "speech.cpp", SourceURL: "https://huggingface.co/sakasegawa/Qwen3-ASR-1.7B-GGUF/blob/81e2423d24073cdeeccb5951df16accc89e075a2/Qwen3-ASR-1.7B-Q8_0.gguf",
		Files: []ModelFile{
			{Path: "Qwen3-ASR-1.7B-Q8_0.gguf", Bytes: 2176109216, SHA256: "5f219b78a1d9c3b9e97da27708b36f8a0bc1bfc1650b541c0a6dbaf87c9a62d0", DownloadURL: "https://huggingface.co/sakasegawa/Qwen3-ASR-1.7B-GGUF/resolve/81e2423d24073cdeeccb5951df16accc89e075a2/Qwen3-ASR-1.7B-Q8_0.gguf"},
		},
	},
}

func CatalogModelCount() int { return len(recommendations) }

func RecommendedModels() []Recommendation {
	models := make([]Recommendation, len(recommendations))
	for i, model := range recommendations {
		model.Files = slices.Clone(model.Files)
		models[i] = model
	}
	return models
}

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
	model := r.ID
	if r.ID == "qwen3-asr-0-6b" {
		model = "Qwen3-ASR-0.6B"
	}
	return Manifest{
		ID: r.ID, DisplayName: r.Name, Model: model, SampleRate: SampleRate,
		Transport: "local_http", Endpoint: "http://127.0.0.1:8764/v1/audio/transcriptions",
		ModelFiles: manifestModelFiles(r.Files),
	}
}

const managedTransport = "managed"

func (r Recommendation) hadLegacyDownload() bool {
	return r.ID != "sherpa-paraformer-zh" && r.ID != "sherpa-firered-asr2-ctc"
}

// ManagedManifest links pinned catalog files to the bundled runtime.
func (r Recommendation) ManagedManifest() Manifest {
	return Manifest{
		ID: r.ID, DisplayName: r.Name, SampleRate: SampleRate,
		Transport: managedTransport, ModelFiles: manifestModelFiles(r.Files),
	}
}

func manifestModelFiles(files []ModelFile) []ModelFile {
	manifestFiles := slices.Clone(files)
	for i := range manifestFiles {
		manifestFiles[i].DownloadURL = ""
	}
	return manifestFiles
}
