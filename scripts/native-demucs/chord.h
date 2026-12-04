#pragma once

#include "ort_shared.h"

#include <algorithm>
#include <array>
#include <cmath>
#include <cstdint>
#include <cstring>
#include <fstream>
#include <stdexcept>
#include <vector>

struct ChordFrame {
    int32_t chord_id;  // 0..169 matching ChordMini config.json (168=X, 169=N)
    float confidence;  // max softmax probability
    float chroma[12];  // neural pitch-class activity derived from 170-class softmax
};

class ChordAnalyzer {
    static constexpr int kSr = 22050;
    static constexpr int kSeqLen = 108;
    static constexpr int kBatchWindows = 16;
    static constexpr int kNBins = 144;
    static constexpr int kNumChords = 170;
    static constexpr int kSmoothKernel = 9;
    static constexpr uint32_t kPlanMagic = 0x5451434du;

    struct OctavePlan {
        uint32_t index = 0;
        double sample_rate = 0.0;
        uint32_t hop_length = 0;
        uint32_t fft_size = 0;
        uint32_t bin_start = 0;
        uint32_t bin_count = 0;
    };

    struct CqtPlan {
        double sample_rate = 22050.0;
        uint32_t hop_length = 2048;
        uint32_t n_bins = 144;
        uint32_t early_downsample_count = 1;
        uint32_t output_kind = 1;
        uint32_t tap_count = 0;
        uint32_t delay = 0;
        float gain = 1.4142135623730951f;
        std::vector<OctavePlan> octaves;
        std::vector<uint32_t> row_offsets;
        std::vector<uint32_t> fft_bins;
        std::vector<float> coefficients;     // interleaved [re, im]
        std::vector<float> half_coefficients; // symmetric Kaiser FIR half-taps
    };

    Ort::Session session{nullptr};
    CqtPlan plan;
    std::array<std::array<float, 12>, kNumChords> chord_chroma{};

    static uint32_t read_u32(const uint8_t* p) {
        uint32_t v = 0;
        std::memcpy(&v, p, sizeof(v));
        return v;
    }

    static double read_f64(const uint8_t* p) {
        double v = 0.0;
        std::memcpy(&v, p, sizeof(v));
        return v;
    }

    void init_chord_templates() {
        // Matches ChordMini config.json ordering per root r in 0..11 (C..B):
        // 0:min, 1:maj, 2:dim, 3:aug, 4:min6, 5:maj6, 6:min7, 7:minmaj7,
        // 8:maj7, 9:7, 10:dim7, 11:hdim7, 12:sus2, 13:sus4. 168=X, 169=N.
        constexpr std::array<std::array<int, 4>, 14> intervals{{
            {{0, 3, 7, -1}}, // min
            {{0, 4, 7, -1}}, // maj
            {{0, 3, 6, -1}}, // dim
            {{0, 4, 8, -1}}, // aug
            {{0, 3, 7, 9}},  // min6
            {{0, 4, 7, 9}},  // maj6
            {{0, 3, 7, 10}}, // min7
            {{0, 3, 7, 11}}, // minmaj7
            {{0, 4, 7, 11}}, // maj7
            {{0, 4, 7, 10}}, // 7
            {{0, 3, 6, 9}},  // dim7
            {{0, 3, 6, 10}}, // hdim7
            {{0, 2, 7, -1}}, // sus2
            {{0, 5, 7, -1}}, // sus4
        }};
        for (int root = 0; root < 12; ++root) {
            for (int q = 0; q < 14; ++q) {
                const int id = root * 14 + q;
                const auto& iv = intervals[q];
                int count = 0;
                for (int step : iv) if (step >= 0) ++count;
                const float w = 1.0f / static_cast<float>(count);
                for (int step : iv) {
                    if (step >= 0) {
                        chord_chroma[id][(root + step) % 12] = w;
                    }
                }
            }
        }
    }

    void load_cqt_plan(const std::filesystem::path& dir) {
        std::vector<uint8_t> owned;
        const uint8_t* data = nullptr;
        size_t size = 0;
        const auto disk = dir / L"cqt-plan.bin";
        if (std::filesystem::exists(disk)) {
            std::ifstream in(disk, std::ios::binary | std::ios::ate);
            if (!in) throw std::runtime_error("could not read cqt-plan.bin");
            size = static_cast<size_t>(in.tellg());
            owned.resize(size);
            in.seekg(0);
            in.read(reinterpret_cast<char*>(owned.data()), static_cast<std::streamsize>(size));
            data = owned.data();
        } else {
            const auto res = mygo_ort::load_embedded_resource(mygo_ort::kResCqtPlanBin);
            if (res.empty()) throw std::runtime_error("missing cqt-plan.bin resource");
            data = static_cast<const uint8_t*>(res.data);
            size = res.size;
        }

        if (size < 128 || read_u32(data) != kPlanMagic || read_u32(data + 8) != 128) {
            throw std::runtime_error("invalid cqt-plan.bin header");
        }
        const uint32_t payload_size = read_u32(data + 60);
        if (128u + payload_size != size) {
            throw std::runtime_error("invalid cqt-plan.bin payload size");
        }
        plan.output_kind = read_u32(data + 12);
        plan.sample_rate = read_f64(data + 16);
        plan.hop_length = read_u32(data + 24);
        plan.n_bins = read_u32(data + 28);
        plan.early_downsample_count = read_u32(data + 36);
        const uint32_t octave_count = read_u32(data + 48);
        plan.tap_count = read_u32(data + 52);
        const uint32_t coeff_count = read_u32(data + 56);
        const uint32_t octaves_off = read_u32(data + 72);
        const uint32_t row_offsets_off = read_u32(data + 76);
        const uint32_t fft_bins_off = read_u32(data + 80);
        const uint32_t coeffs_off = read_u32(data + 84);
        const uint32_t downsample_off = read_u32(data + 92);

        if (plan.n_bins != kNBins || octave_count == 0 || plan.tap_count == 0 || (plan.tap_count % 2) == 0) {
            throw std::runtime_error("unsupported cqt-plan.bin parameters");
        }
        plan.delay = (plan.tap_count - 1) / 2;
        const uint32_t half_taps = (plan.tap_count + 1) / 2;

        auto check_bounds = [&](uint32_t off, size_t bytes) {
            if (off < 128 || static_cast<size_t>(off) + bytes > size) {
                throw std::runtime_error("corrupt cqt-plan.bin section bounds");
            }
        };
        check_bounds(octaves_off, static_cast<size_t>(octave_count) * 32);
        check_bounds(row_offsets_off, static_cast<size_t>(plan.n_bins + 1) * 4);
        check_bounds(fft_bins_off, static_cast<size_t>(coeff_count) * 4);
        check_bounds(coeffs_off, static_cast<size_t>(coeff_count) * 8);
        check_bounds(downsample_off, static_cast<size_t>(half_taps) * 4);

        plan.octaves.resize(octave_count);
        for (uint32_t i = 0; i < octave_count; ++i) {
            const uint8_t* p = data + octaves_off + i * 32;
            plan.octaves[i] = {
                read_u32(p + 0),
                read_f64(p + 4),
                read_u32(p + 12),
                read_u32(p + 16),
                read_u32(p + 20),
                read_u32(p + 24),
            };
        }
        plan.row_offsets.resize(plan.n_bins + 1);
        std::memcpy(plan.row_offsets.data(), data + row_offsets_off, plan.row_offsets.size() * 4);
        plan.fft_bins.resize(coeff_count);
        std::memcpy(plan.fft_bins.data(), data + fft_bins_off, plan.fft_bins.size() * 4);
        plan.coefficients.resize(static_cast<size_t>(coeff_count) * 2);
        std::memcpy(plan.coefficients.data(), data + coeffs_off, plan.coefficients.size() * 4);
        plan.half_coefficients.resize(half_taps);
        std::memcpy(plan.half_coefficients.data(), data + downsample_off, plan.half_coefficients.size() * 4);
    }

    std::vector<float> downsample_2x(const std::vector<float>& input) const {
        const size_t in_count = input.size();
        const size_t out_count = (in_count + 1) / 2;
        std::vector<float> output(out_count, 0.0f);
        const int delay = static_cast<int>(plan.delay);
        const int taps = static_cast<int>(plan.tap_count);
        const float* hc = plan.half_coefficients.data();
        for (size_t i = 0; i < out_count; ++i) {
            const int center = static_cast<int>(i * 2);
            double acc = 0.0;
            const int tap_lo = std::max(0, delay - center);
            const int tap_hi = std::min(taps, static_cast<int>(in_count) - center + delay);
            for (int tap = tap_lo; tap < tap_hi; ++tap) {
                const int src = center + tap - delay;
                const int dist = std::abs(tap - delay);
                acc += static_cast<double>(input[src]) * static_cast<double>(hc[dist]);
            }
            output[i] = static_cast<float>(acc * static_cast<double>(plan.gain));
        }
        return output;
    }

    int compute_cqt(const std::vector<float>& wave22k, std::vector<float>& features_out) const {
        if (wave22k.size() < (size_t{1} << plan.early_downsample_count)) {
            return 0;
        }
        // Compute exact frame count = min over octaves of (1 + floor(octave_samples / hop_length)).
        size_t samples = wave22k.size();
        for (uint32_t d = 0; d < plan.early_downsample_count; ++d) {
            samples = (samples + 1) / 2;
        }
        size_t frame_count = SIZE_MAX;
        size_t oct_samples = samples;
        for (size_t oi = 0; oi < plan.octaves.size(); ++oi) {
            if (oi > 0) oct_samples = (oct_samples + 1) / 2;
            const size_t f = 1 + oct_samples / plan.octaves[oi].hop_length;
            frame_count = std::min(frame_count, f);
        }
        if (frame_count == 0 || frame_count == SIZE_MAX) return 0;

        features_out.assign(frame_count * kNBins, 0.0f);
        std::vector<float> current = wave22k;
        for (uint32_t d = 0; d < plan.early_downsample_count; ++d) {
            current = downsample_2x(current);
        }

        std::vector<float> fft_buf;
        for (size_t oi = 0; oi < plan.octaves.size(); ++oi) {
            if (oi > 0) {
                current = downsample_2x(current);
            }
            const auto& oct = plan.octaves[oi];
            const int fft_size = static_cast<int>(oct.fft_size);
            const int half_fft = fft_size / 2;
            fft_buf.resize(static_cast<size_t>(fft_size) * 2);

            for (size_t f = 0; f < frame_count; ++f) {
                const int base = static_cast<int>(f * oct.hop_length) - half_fft;
                for (int k = 0; k < fft_size; ++k) {
                    const int src = base + k;
                    fft_buf[2 * k] = (src >= 0 && src < static_cast<int>(current.size())) ? current[src] : 0.0f;
                    fft_buf[2 * k + 1] = 0.0f;
                }
                mygo_ort::fft_radix2_inplace(fft_buf.data(), fft_size);

                for (uint32_t lb = 0; lb < oct.bin_count; ++lb) {
                    const uint32_t gb = oct.bin_start + lb;
                    const uint32_t c_start = plan.row_offsets[gb];
                    const uint32_t c_end = plan.row_offsets[gb + 1];
                    float sum_re = 0.0f;
                    float sum_im = 0.0f;
                    for (uint32_t ci = c_start; ci < c_end; ++ci) {
                        const uint32_t bin = plan.fft_bins[ci];
                        const float c_re = plan.coefficients[2 * ci];
                        const float c_im = plan.coefficients[2 * ci + 1];
                        const float s_re = fft_buf[2 * bin];
                        const float s_im = fft_buf[2 * bin + 1];
                        sum_re += c_re * s_re - c_im * s_im;
                        sum_im += c_re * s_im + c_im * s_re;
                    }
                    const float mag = std::sqrt(sum_re * sum_re + sum_im * sum_im);
                    features_out[f * kNBins + gb] = (plan.output_kind == 0) ? mag : std::log(mag + 1e-6f);
                }
            }
        }
        return static_cast<int>(frame_count);
    }

public:
    static bool available(const std::filesystem::path& dir) {
        const bool has_model = std::filesystem::exists(dir / L"chordnet.onnx") ||
            !mygo_ort::load_embedded_resource(mygo_ort::kResChordNetOnnx).empty();
        const bool has_plan = std::filesystem::exists(dir / L"cqt-plan.bin") ||
            !mygo_ort::load_embedded_resource(mygo_ort::kResCqtPlanBin).empty();
        return std::filesystem::exists(dir / L"onnxruntime.dll") && has_model && has_plan;
    }

    static std::unique_ptr<ChordAnalyzer> open(const std::filesystem::path& dir, bool /*gpu*/) {
        auto& env = mygo_ort::ensure_env(dir);
        // Always run ChordNet on CPU: 0 MB VRAM, ~350ms background latency, bit-exact results.
        return std::make_unique<ChordAnalyzer>(env, dir);
    }

    ChordAnalyzer(Ort::Env& env, const std::filesystem::path& dir)
        : session(mygo_ort::open_session(env, dir / L"chordnet.onnx", mygo_ort::kResChordNetOnnx, false, 4, false)) {
        init_chord_templates();
        load_cqt_plan(dir);
    }

    std::vector<ChordFrame> analyze(const std::vector<float>& mono_in, int rate) {
        std::vector<ChordFrame> out;
        if (mono_in.empty()) return out;
        std::vector<float> wave = (rate == kSr) ? mono_in : resample(mono_in, 1, rate, kSr);
        std::vector<float> features;
        const int frames = compute_cqt(wave, features);
        if (frames <= 0) return out;

        const int total_windows = (frames + kSeqLen - 1) / kSeqLen;
        std::vector<float> raw_logits(static_cast<size_t>(frames) * kNumChords, 0.0f);
        std::vector<float> batch_in(static_cast<size_t>(kBatchWindows) * kSeqLen * kNBins, 0.0f);
        const auto memory = Ort::MemoryInfo::CreateCpu(OrtArenaAllocator, OrtMemTypeDefault);
        const int64_t in_shape[]{kBatchWindows, kSeqLen, kNBins};
        const char* input_names[]{"features"};
        const char* output_names[]{"logits"};

        for (int w0 = 0; w0 < total_windows; w0 += kBatchWindows) {
            std::fill(batch_in.begin(), batch_in.end(), 0.0f);
            const int w_count = std::min(kBatchWindows, total_windows - w0);
            for (int w = 0; w < w_count; ++w) {
                const int f_start = (w0 + w) * kSeqLen;
                const int f_copy = std::min(kSeqLen, frames - f_start);
                if (f_copy > 0) {
                    std::copy(
                        features.begin() + static_cast<size_t>(f_start) * kNBins,
                        features.begin() + static_cast<size_t>(f_start + f_copy) * kNBins,
                        batch_in.begin() + static_cast<size_t>(w) * kSeqLen * kNBins);
                }
            }
            auto tensor = Ort::Value::CreateTensor<float>(memory, batch_in.data(), batch_in.size(), in_shape, 3);
            auto run_opts = mygo_ort::low_memory_run_options();
            auto res = session.Run(run_opts, input_names, &tensor, 1, output_names, 1);
            const float* logits = res[0].GetTensorData<float>();
            if (res[0].GetTensorTypeAndShapeInfo().GetElementCount() != static_cast<size_t>(kBatchWindows) * kSeqLen * kNumChords) {
                throw std::runtime_error("unexpected ChordNet logits shape");
            }
            for (int w = 0; w < w_count; ++w) {
                const int f_start = (w0 + w) * kSeqLen;
                const int f_copy = std::min(kSeqLen, frames - f_start);
                if (f_copy > 0) {
                    const float* src = logits + static_cast<size_t>(w) * kSeqLen * kNumChords;
                    std::copy(
                        src,
                        src + static_cast<size_t>(f_copy) * kNumChords,
                        raw_logits.begin() + static_cast<size_t>(f_start) * kNumChords);
                }
            }
        }

        // 9-frame uniform temporal smoothing (matching ChordMini config.json smoothingKernel=9) + softmax.
        out.resize(frames);
        constexpr int half_k = kSmoothKernel / 2; // 4
        std::array<float, kNumChords> smoothed{};
        for (int t = 0; t < frames; ++t) {
            const int lo = std::max(0, t - half_k);
            const int hi = std::min(frames - 1, t + half_k);
            const float inv_w = 1.0f / static_cast<float>(hi - lo + 1);
            smoothed.fill(0.0f);
            for (int k = lo; k <= hi; ++k) {
                const float* row = raw_logits.data() + static_cast<size_t>(k) * kNumChords;
                for (int c = 0; c < kNumChords; ++c) {
                    smoothed[c] += row[c];
                }
            }
            float hi_val = smoothed[0] * inv_w;
            for (int c = 0; c < kNumChords; ++c) {
                smoothed[c] *= inv_w;
                hi_val = std::max(hi_val, smoothed[c]);
            }
            float sum = 0.0f;
            int best_c = 0;
            float best_p = -1.0f;
            for (int c = 0; c < kNumChords; ++c) {
                smoothed[c] = std::exp(smoothed[c] - hi_val);
                sum += smoothed[c];
            }
            const float inv_s = sum > 0.0f ? 1.0f / sum : 0.0f;
            ChordFrame cf{};
            for (int c = 0; c < kNumChords; ++c) {
                const float p = smoothed[c] * inv_s;
                if (p > best_p) {
                    best_p = p;
                    best_c = c;
                }
                if (c < 168 && p > 1e-4f) {
                    const auto& tmpl = chord_chroma[c];
                    for (int pc = 0; pc < 12; ++pc) {
                        cf.chroma[pc] += p * tmpl[pc];
                    }
                }
            }
            cf.chord_id = best_c;
            cf.confidence = best_p;
            out[t] = cf;
        }
        return out;
    }
};
