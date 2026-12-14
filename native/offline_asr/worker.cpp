// [INPUT] Fixed model paths and one framed PCM request at a time.
// [OUTPUT] Ready, transcript and error frames for the owning audio route.
// [POS] Whisper and Sherpa inference subprocess. Keep CLAUDE.md in sync.
#include <sherpa-onnx/c-api/c-api.h>
#include <whisper.h>

#include <algorithm>
#include <array>
#include <atomic>
#include <chrono>
#include <cstdint>
#include <cstdlib>
#include <cstring>
#include <iostream>
#include <map>
#include <memory>
#include <string>
#include <stdexcept>
#include <thread>
#include <variant>
#include <vector>

#include <sys/types.h>
#include <unistd.h>

namespace {

constexpr uint32_t kProtocol = 3;
constexpr uint32_t kMaxHeader = 1024 * 1024;
constexpr uint32_t kMaxFrames = 16000 * 120;

using JsonValue = std::variant<std::string, int64_t, bool>;
using JsonObject = std::map<std::string, JsonValue>;

void watchdog(pid_t owner) {
  std::thread([owner] {
    for (;;) {
      std::this_thread::sleep_for(std::chrono::milliseconds(500));
      if (getppid() != owner) _exit(86);
    }
  }).detach();
}

void skip_ws(const std::string& s, size_t& i) {
  while (i < s.size() && (s[i] == ' ' || s[i] == '\n' || s[i] == '\r' || s[i] == '\t')) ++i;
}

bool hex4(const std::string& s, size_t& i, uint32_t& value) {
  if (i + 4 > s.size()) return false;
  value = 0;
  for (int n = 0; n < 4; ++n) {
    char c = s[i++];
    value <<= 4;
    if (c >= '0' && c <= '9') value |= static_cast<uint32_t>(c - '0');
    else if (c >= 'a' && c <= 'f') value |= static_cast<uint32_t>(c - 'a' + 10);
    else if (c >= 'A' && c <= 'F') value |= static_cast<uint32_t>(c - 'A' + 10);
    else return false;
  }
  return true;
}

void append_utf8(std::string& out, uint32_t cp) {
  if (cp <= 0x7f) out.push_back(static_cast<char>(cp));
  else if (cp <= 0x7ff) {
    out.push_back(static_cast<char>(0xc0 | (cp >> 6)));
    out.push_back(static_cast<char>(0x80 | (cp & 0x3f)));
  } else if (cp <= 0xffff) {
    out.push_back(static_cast<char>(0xe0 | (cp >> 12)));
    out.push_back(static_cast<char>(0x80 | ((cp >> 6) & 0x3f)));
    out.push_back(static_cast<char>(0x80 | (cp & 0x3f)));
  } else {
    out.push_back(static_cast<char>(0xf0 | (cp >> 18)));
    out.push_back(static_cast<char>(0x80 | ((cp >> 12) & 0x3f)));
    out.push_back(static_cast<char>(0x80 | ((cp >> 6) & 0x3f)));
    out.push_back(static_cast<char>(0x80 | (cp & 0x3f)));
  }
}

bool parse_string(const std::string& s, size_t& i, std::string& out) {
  if (i >= s.size() || s[i++] != '"') return false;
  while (i < s.size()) {
    unsigned char c = static_cast<unsigned char>(s[i++]);
    if (c == '"') return true;
    if (c < 0x20) return false;
    if (c != '\\') { out.push_back(static_cast<char>(c)); continue; }
    if (i >= s.size()) return false;
    char e = s[i++];
    switch (e) {
      case '"': out.push_back('"'); break;
      case '\\': out.push_back('\\'); break;
      case '/': out.push_back('/'); break;
      case 'b': out.push_back('\b'); break;
      case 'f': out.push_back('\f'); break;
      case 'n': out.push_back('\n'); break;
      case 'r': out.push_back('\r'); break;
      case 't': out.push_back('\t'); break;
      case 'u': {
        uint32_t cp;
        if (!hex4(s, i, cp)) return false;
        if (cp >= 0xd800 && cp <= 0xdbff) {
          if (i + 2 > s.size() || s[i++] != '\\' || s[i++] != 'u') return false;
          uint32_t low;
          if (!hex4(s, i, low) || low < 0xdc00 || low > 0xdfff) return false;
          cp = 0x10000 + ((cp - 0xd800) << 10) + low - 0xdc00;
        } else if (cp >= 0xdc00 && cp <= 0xdfff) return false;
        append_utf8(out, cp);
        break;
      }
      default: return false;
    }
  }
  return false;
}

bool parse_object(const std::string& s, JsonObject& out) {
  size_t i = 0;
  skip_ws(s, i);
  if (i >= s.size() || s[i++] != '{') return false;
  skip_ws(s, i);
  if (i < s.size() && s[i] == '}') { ++i; skip_ws(s, i); return i == s.size(); }
  while (i < s.size()) {
    std::string key;
    if (!parse_string(s, i, key)) return false;
    skip_ws(s, i);
    if (i >= s.size() || s[i++] != ':') return false;
    skip_ws(s, i);
    JsonValue value;
    if (i < s.size() && s[i] == '"') {
      std::string v;
      if (!parse_string(s, i, v)) return false;
      value = std::move(v);
    } else if (i < s.size() && (s[i] == '-' || (s[i] >= '0' && s[i] <= '9'))) {
      size_t start = i;
      if (s[i] == '-') ++i;
      if (i >= s.size() || s[i] < '0' || s[i] > '9') return false;
      while (i < s.size() && s[i] >= '0' && s[i] <= '9') ++i;
      try { value = static_cast<int64_t>(std::stoll(s.substr(start, i - start))); }
      catch (...) { return false; }
    } else if (s.compare(i, 4, "true") == 0) { value = true; i += 4; }
    else if (s.compare(i, 5, "false") == 0) { value = false; i += 5; }
    else return false;
    if (!out.emplace(std::move(key), std::move(value)).second) return false;
    skip_ws(s, i);
    if (i < s.size() && s[i] == '}') { ++i; skip_ws(s, i); return i == s.size(); }
    if (i >= s.size() || s[i++] != ',') return false;
    skip_ws(s, i);
  }
  return false;
}

const std::string* get_string(const JsonObject& o, const char* key) {
  auto it = o.find(key);
  return it == o.end() ? nullptr : std::get_if<std::string>(&it->second);
}

const int64_t* get_int(const JsonObject& o, const char* key) {
  auto it = o.find(key);
  return it == o.end() ? nullptr : std::get_if<int64_t>(&it->second);
}

std::string json_escape(const std::string& s) {
  std::string out;
  out.reserve(s.size() + 8);
  static const char hex[] = "0123456789abcdef";
  for (unsigned char c : s) {
    switch (c) {
      case '"': out += "\\\""; break;
      case '\\': out += "\\\\"; break;
      case '\b': out += "\\b"; break;
      case '\f': out += "\\f"; break;
      case '\n': out += "\\n"; break;
      case '\r': out += "\\r"; break;
      case '\t': out += "\\t"; break;
      default:
        if (c < 0x20) { out += "\\u00"; out.push_back(hex[c >> 4]); out.push_back(hex[c & 15]); }
        else out.push_back(static_cast<char>(c));
    }
  }
  return out;
}

bool read_exact(char* p, size_t n) {
  std::cin.read(p, static_cast<std::streamsize>(n));
  return static_cast<size_t>(std::cin.gcount()) == n;
}

bool write_frame(const std::string& payload) {
  if (payload.size() > kMaxHeader) return false;
  uint32_t n = static_cast<uint32_t>(payload.size());
  const char prefix[4] = {static_cast<char>(n >> 24), static_cast<char>(n >> 16), static_cast<char>(n >> 8), static_cast<char>(n)};
  std::cout.write(prefix, sizeof(prefix));
  std::cout.write(payload.data(), static_cast<std::streamsize>(payload.size()));
  std::cout.flush();
  return static_cast<bool>(std::cout);
}

bool response(const std::string& id, const std::string& type, const std::string& body) {
  std::string p = "{\"version\":3,\"id\":\"" + json_escape(id) + "\",\"type\":\"" + type + "\"" + body + "}";
  return write_frame(p);
}

std::string argument(int argc, char** argv, const std::string& name) {
  for (int i = 1; i + 1 < argc; ++i) if (argv[i] == name) return argv[i + 1];
  return {};
}

bool has_argument(int argc, char** argv, const std::string& name) {
  for (int i = 1; i < argc; ++i) if (argv[i] == name) return true;
  return false;
}

std::string version() {
  return std::string("mimac-offline-asr-worker 3 (sherpa-onnx ") + SherpaOnnxGetVersionStr() + ", whisper.cpp " + whisper_version() + ")";
}

void whisper_silent(enum ggml_log_level, const char*, void*) {}

struct Args {
  std::string type, id, model, tokens, encoder, decoder, joiner;
};

bool parse_args(int argc, char** argv, Args& a, bool& show_version) {
  show_version = has_argument(argc, argv, "--version");
  if (show_version) return true;
  if (argument(argc, argv, "--protocol-version") != "3") return false;
  a.type = argument(argc, argv, "--model-type");
  a.id = argument(argc, argv, "--model-id");
  a.model = argument(argc, argv, "--model");
  a.tokens = argument(argc, argv, "--tokens");
  a.encoder = argument(argc, argv, "--encoder");
  a.decoder = argument(argc, argv, "--decoder");
  a.joiner = argument(argc, argv, "--joiner");
  if (a.id.empty()) return false;
  if (a.type == "whisper") return !a.model.empty();
  if (a.type == "paraformer" || a.type == "sensevoice" || a.type == "firered") return !a.model.empty() && !a.tokens.empty();
  if (a.type == "parakeet") return !a.encoder.empty() && !a.decoder.empty() && !a.joiner.empty() && !a.tokens.empty();
  return false;
}

std::string whisper_provider() {
#if defined(__arm64__) || defined(__aarch64__)
  return "metal";
#else
  return "cpu";
#endif
}

const SherpaOnnxOfflineRecognizer* make_sherpa(const Args& a, const char* provider) {
  SherpaOnnxOfflineRecognizerConfig c{};
  c.feat_config.sample_rate = 16000;
  c.feat_config.feature_dim = 80;
  c.model_config.tokens = a.tokens.c_str();
  c.model_config.provider = provider;
  c.model_config.num_threads = static_cast<int32_t>(std::max(1u, std::min(4u, std::thread::hardware_concurrency())));
  c.decoding_method = "greedy_search";
  c.max_active_paths = 4;
  c.model_config.debug = 0;
  if (a.type == "paraformer") c.model_config.paraformer.model = a.model.c_str();
  else if (a.type == "sensevoice") {
    c.model_config.sense_voice.model = a.model.c_str();
    c.model_config.sense_voice.language = "auto";
    c.model_config.sense_voice.use_itn = 1;
  } else if (a.type == "firered") c.model_config.fire_red_asr_ctc.model = a.model.c_str();
  else if (a.type == "parakeet") {
    c.model_config.transducer.encoder = a.encoder.c_str();
    c.model_config.transducer.decoder = a.decoder.c_str();
    c.model_config.transducer.joiner = a.joiner.c_str();
    c.model_config.model_type = "nemo_transducer";
  }
  return SherpaOnnxCreateOfflineRecognizer(&c);
}

std::string run_sherpa(const SherpaOnnxOfflineRecognizer* recognizer, const std::vector<float>& pcm) {
  const SherpaOnnxOfflineStream* stream = SherpaOnnxCreateOfflineStream(recognizer);
  if (!stream) throw std::runtime_error("could not create offline stream");
  SherpaOnnxAcceptWaveformOffline(stream, 16000, pcm.data(), static_cast<int32_t>(pcm.size()));
  SherpaOnnxDecodeOfflineStream(recognizer, stream);
  const SherpaOnnxOfflineRecognizerResult* result = SherpaOnnxGetOfflineStreamResult(stream);
  std::string text = result && result->text ? result->text : "";
  if (result) SherpaOnnxDestroyOfflineRecognizerResult(result);
  SherpaOnnxDestroyOfflineStream(stream);
  return text;
}

struct WhisperDeleter { void operator()(whisper_context* p) const { if (p) whisper_free(p); } };
using WhisperPtr = std::unique_ptr<whisper_context, WhisperDeleter>;

WhisperPtr make_whisper(const Args& a) {
  whisper_context_params p = whisper_context_default_params();
#if defined(__arm64__) || defined(__aarch64__)
  p.use_gpu = true;
#else
  p.use_gpu = false;
#endif
  whisper_log_set(whisper_silent, nullptr);
  return WhisperPtr(whisper_init_from_file_with_params(a.model.c_str(), p));
}

std::string run_whisper(whisper_context* ctx, const std::vector<float>& pcm, const std::string& language) {
  whisper_full_params p = whisper_full_default_params(WHISPER_SAMPLING_GREEDY);
  p.n_threads = 4;
  p.translate = false;
  p.no_context = true;
  p.single_segment = false;
  p.print_special = false;
  p.print_progress = false;
  p.print_realtime = false;
  p.print_timestamps = false;
  p.token_timestamps = false;
  p.language = language == "auto" ? "auto" : language.c_str();
  if (whisper_full(ctx, p, pcm.data(), static_cast<int>(pcm.size())) != 0) throw std::runtime_error("whisper transcription failed");
  std::string out;
  int count = whisper_full_n_segments(ctx);
  for (int i = 0; i < count; ++i) out += whisper_full_get_segment_text(ctx, i);
  return out;
}

}  // namespace

int main(int argc, char** argv) {
  bool show_version = false;
  Args args;
  if (!parse_args(argc, argv, args, show_version)) {
    std::cerr << "usage: mimac-offline-asr-worker --protocol-version 3 --model-type TYPE --model-id ID [model paths]\n";
    return 2;
  }
  if (show_version) { std::cout << version() << "\n"; return 0; }

  const pid_t parent_pid = getppid();
  if (parent_pid <= 1) return 2;
  watchdog(parent_pid);

  const SherpaOnnxOfflineRecognizer* sherpa = nullptr;
  WhisperPtr whisper;
  std::string provider;
  try {
    if (args.type == "whisper") {
      whisper = make_whisper(args);
      if (!whisper) throw std::runtime_error("could not load Whisper model");
      provider = whisper_provider();
    } else {
      sherpa = make_sherpa(args, "cpu");
      provider = "cpu";
      if (!sherpa) throw std::runtime_error("could not load Sherpa-ONNX model using CPU");
    }
  } catch (const std::exception& e) {
    std::cerr << "offline ASR model load failed: " << e.what() << "\n";
    if (sherpa) SherpaOnnxDestroyOfflineRecognizer(sherpa);
    return 3;
  }

  if (!write_frame("{\"version\":3,\"type\":\"ready\",\"model_type\":\"" + json_escape(args.type) + "\",\"model_id\":\"" + json_escape(args.id) + "\",\"provider\":\"" + provider + "\"}")) {
    if (sherpa) SherpaOnnxDestroyOfflineRecognizer(sherpa);
    return 4;
  }

  for (;;) {
    char prefix[4];
    std::cin.read(prefix, 4);
    auto got = std::cin.gcount();
    if (got == 0 && std::cin.eof()) break;
    if (got != 4) break;
    uint32_t n = (static_cast<uint32_t>(static_cast<unsigned char>(prefix[0])) << 24) |
                 (static_cast<uint32_t>(static_cast<unsigned char>(prefix[1])) << 16) |
                 (static_cast<uint32_t>(static_cast<unsigned char>(prefix[2])) << 8) |
                  static_cast<uint32_t>(static_cast<unsigned char>(prefix[3]));
    if (n == 0 || n > kMaxHeader) break;
    std::string header(n, '\0');
    if (!read_exact(header.data(), header.size())) break;
    JsonObject object;
    if (!parse_object(header, object)) break;
    const auto* id = get_string(object, "id");
    if (!id || id->empty()) break;
    const auto* v = get_int(object, "version");
    const auto* op = get_string(object, "op");
    const auto* rate = get_int(object, "sample_rate");
    const auto* channels = get_int(object, "channels");
    const auto* format = get_string(object, "sample_format");
    const auto* frames = get_int(object, "frames");
    const auto* lang = get_string(object, "language");
    if (!v || *v != kProtocol || !op || *op != "transcribe" || !rate || *rate != 16000 || !channels || *channels != 1 ||
        !format || *format != "s16le" || !frames || *frames <= 0 || *frames > kMaxFrames) {
      response(*id, "error", ",\"error\":\"invalid transcribe request\"");
      break;
    }
    std::vector<char> bytes(static_cast<size_t>(*frames) * 2);
    if (!read_exact(bytes.data(), bytes.size())) break;
    std::vector<float> pcm(static_cast<size_t>(*frames));
    for (size_t i = 0; i < pcm.size(); ++i) {
      uint16_t u = static_cast<unsigned char>(bytes[i * 2]) | (static_cast<uint16_t>(static_cast<unsigned char>(bytes[i * 2 + 1])) << 8);
      int16_t s;
      std::memcpy(&s, &u, sizeof(s));
      pcm[i] = static_cast<float>(s) / 32768.0f;
    }
    try {
      std::string text = args.type == "whisper" ? run_whisper(whisper.get(), pcm, lang ? *lang : "auto") : run_sherpa(sherpa, pcm);
      if (!response(*id, "result", ",\"text\":\"" + json_escape(text) + "\"")) break;
    } catch (const std::exception& e) {
      if (!response(*id, "error", ",\"error\":\"" + json_escape(e.what()) + "\"")) break;
    }
  }

  if (sherpa) SherpaOnnxDestroyOfflineRecognizer(sherpa);
  return 0;
}
