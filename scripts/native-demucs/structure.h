#pragma once

#include "ort_shared.h"

#include <algorithm>
#include <array>
#include <cmath>
#include <cstdint>
#include <vector>

struct StructureResult {
    std::vector<float> beat_times; // [N] requantized beat times in seconds
    std::vector<float> bound;      // [N-1] boundary probabilities (0..1)
    std::vector<float> label;      // [N*9] softmax over {silence,verse,chorus,intro,outro,inst,bridge,pre-chorus,post-chorus}
    std::vector<uint8_t> affinity; // [N*N] round(255 * P(same_segment || same_section))
};

class StructureAnalyzer {
    static constexpr int kSr = 22050;
    static constexpr int kNfft = 1024;
    static constexpr int kHop = 256;
    static constexpr int kNMels = 64;
    static constexpr int kNBins = kNfft / 2 + 1; // 513
    static constexpr int kMelFrames = 64;
    static constexpr int kPad = (kHop * kMelFrames - 2) / 2; // 8191
    static constexpr int kWinSamples = 2 * kPad;              // 16382
    static constexpr int kMaxBeats = 384;
    static constexpr int kClasses = 9;

    Ort::Session session{nullptr};
    std::array<float, kNfft> hann{};
    std::vector<float> mel_fb; // [kNMels * kNBins]

    static double hz_to_mel_htk(double f) {
        return 2595.0 * std::log10(1.0 + f / 700.0);
    }

    static double mel_to_hz_htk(double m) {
        return 700.0 * (std::pow(10.0, m / 2595.0) - 1.0);
    }

    void init_mel_frontend() {
        for (int n = 0; n < kNfft; ++n) {
            hann[n] = static_cast<float>(0.5 * (1.0 - std::cos(2.0 * std::numbers::pi * n / kNfft)));
        }
        // Matches torchaudio.functional.melscale_fbanks(n_freqs=513, f_min=0, f_max=11025, n_mels=64, sr=22050, norm=None, mel_scale='htk').
        mel_fb.assign(kNMels * kNBins, 0.0f);
        std::array<double, kNMels + 2> f_pts{};
        const double m_min = hz_to_mel_htk(0.0);
        const double m_max = hz_to_mel_htk(kSr * 0.5);
        for (int i = 0; i < kNMels + 2; ++i) {
            const double m = m_min + (m_max - m_min) * static_cast<double>(i) / static_cast<double>(kNMels + 1);
            f_pts[i] = mel_to_hz_htk(m);
        }
        for (int m = 0; m < kNMels; ++m) {
            const double left = f_pts[m];
            const double center = f_pts[m + 1];
            const double right = f_pts[m + 2];
            const double down_denom = std::max(1e-12, center - left);
            const double up_denom = std::max(1e-12, right - center);
            float* row = mel_fb.data() + m * kNBins;
            for (int b = 0; b < kNBins; ++b) {
                const double freq = (kSr * 0.5) * static_cast<double>(b) / static_cast<double>(kNBins - 1);
                const double down = (freq - left) / down_denom;
                const double up = (right - freq) / up_denom;
                row[b] = static_cast<float>(std::max(0.0, std::min(down, up)));
            }
        }
    }

    void compute_mel_window(const float* window, float* dst) const {
        constexpr int center_pad = kNfft / 2; // 512
        std::array<float, kWinSamples + 2 * center_pad> padded{};
        for (int k = 0; k < center_pad; ++k) {
            padded[k] = window[center_pad - k];
        }
        std::copy(window, window + kWinSamples, padded.begin() + center_pad);
        for (int k = 0; k < center_pad; ++k) {
            padded[center_pad + kWinSamples + k] = window[kWinSamples - 2 - k];
        }

        std::array<float, 2 * kNfft> fft_buf{};
        std::array<float, kNBins> power{};
        for (int t = 0; t < kMelFrames; ++t) {
            const float* frame = padded.data() + t * kHop;
            for (int n = 0; n < kNfft; ++n) {
                fft_buf[2 * n] = frame[n] * hann[n];
                fft_buf[2 * n + 1] = 0.0f;
            }
            mygo_ort::fft_radix2_inplace(fft_buf.data(), kNfft);
            for (int b = 0; b < kNBins; ++b) {
                const float re = fft_buf[2 * b];
                const float im = fft_buf[2 * b + 1];
                power[b] = re * re + im * im;
            }
            for (int m = 0; m < kNMels; ++m) {
                const float* row = mel_fb.data() + m * kNBins;
                float acc = 0.0f;
                for (int b = 0; b < kNBins; ++b) {
                    acc += row[b] * power[b];
                }
                dst[m * kMelFrames + t] = 10.0f * std::log10(std::max(acc, 1e-10f));
            }
        }
    }

public:
    static bool available(const std::filesystem::path& dir) {
        return std::filesystem::exists(dir / L"onnxruntime.dll") &&
            (std::filesystem::exists(dir / L"linkseg_9c.onnx") ||
             !mygo_ort::load_embedded_resource(mygo_ort::kResLinkSegOnnx).empty());
    }

    static std::unique_ptr<StructureAnalyzer> open(const std::filesystem::path& dir, bool /*gpu*/) {
        auto& env = mygo_ort::ensure_env(dir);
        // Always run LinkSeg-9c on CPU: 0 MB VRAM, faster than CUDA cold start, bit-exact results.
        return std::make_unique<StructureAnalyzer>(env, dir);
    }

    StructureAnalyzer(Ort::Env& env, const std::filesystem::path& dir)
        : session(mygo_ort::open_session(env, dir / L"linkseg_9c.onnx", mygo_ort::kResLinkSegOnnx, false, 4, false)) {
        init_mel_frontend();
    }

    StructureResult analyze(const std::vector<float>& mono_in, int rate, const std::vector<float>& beats_sec) {
        StructureResult out;
        if (mono_in.empty()) return out;
        std::vector<float> wave = (rate == kSr) ? mono_in : resample(mono_in, 1, rate, kSr);
        if (wave.size() < 64) return out;

        // Quantize beats identically to LinkSeg-web/src/windows.ts (librosa.time_to_frames + fix_frames).
        std::vector<int> frames;
        frames.reserve(beats_sec.size() + 1);
        frames.push_back(0);
        const double max_time = static_cast<double>(wave.size()) / static_cast<double>(kSr);
        for (float t : beats_sec) {
            if (std::isfinite(t) && t >= 0.0f && t <= static_cast<float>(max_time)) {
                frames.push_back(static_cast<int>(std::floor(static_cast<double>(t) * kSr / kHop)));
            }
        }
        std::sort(frames.begin(), frames.end());
        frames.erase(std::unique(frames.begin(), frames.end()), frames.end());
        while (static_cast<int>(frames.size()) > kMaxBeats) {
            std::vector<int> halved;
            halved.reserve((frames.size() + 1) / 2);
            for (size_t i = 0; i < frames.size(); i += 2) {
                halved.push_back(frames[i]);
            }
            frames.swap(halved);
        }
        const int n = static_cast<int>(frames.size());
        if (n < 4) return out;

        out.beat_times.resize(n);
        std::vector<int> sample_starts(n);
        for (int i = 0; i < n; ++i) {
            const double bt = static_cast<double>(frames[i]) * kHop / static_cast<double>(kSr);
            out.beat_times[i] = static_cast<float>(bt);
            sample_starts[i] = std::clamp(static_cast<int>(std::floor(bt * kSr)), 0, static_cast<int>(wave.size()) - 1);
        }

        // Edge-pad waveform by kPad on both sides.
        std::vector<float> padded(wave.size() + 2 * kPad);
        std::fill(padded.begin(), padded.begin() + kPad, wave.front());
        std::copy(wave.begin(), wave.end(), padded.begin() + kPad);
        std::fill(padded.begin() + kPad + wave.size(), padded.end(), wave.back());

        std::vector<float> mel_input(static_cast<size_t>(n) * kNMels * kMelFrames);
        for (int i = 0; i < n; ++i) {
            compute_mel_window(padded.data() + sample_starts[i], mel_input.data() + static_cast<size_t>(i) * kNMels * kMelFrames);
        }

        const auto memory = Ort::MemoryInfo::CreateCpu(OrtArenaAllocator, OrtMemTypeDefault);
        const int64_t shape[]{n, 1, kNMels, kMelFrames};
        auto mel_tensor = Ort::Value::CreateTensor<float>(memory, mel_input.data(), mel_input.size(), shape, 4);
        const char* input_names[]{"mel"};
        const char* output_names[]{"bound", "label", "apred"};
        auto run_opts = mygo_ort::low_memory_run_options();
        auto results = session.Run(run_opts, input_names, &mel_tensor, 1, output_names, 3);

        const float* bound_ptr = results[0].GetTensorData<float>();
        const float* label_ptr = results[1].GetTensorData<float>();
        const float* apred_ptr = results[2].GetTensorData<float>();
        const size_t bound_count = results[0].GetTensorTypeAndShapeInfo().GetElementCount();
        const size_t label_count = results[1].GetTensorTypeAndShapeInfo().GetElementCount();
        const size_t apred_count = results[2].GetTensorTypeAndShapeInfo().GetElementCount();
        if (bound_count != static_cast<size_t>(n - 1) ||
            label_count != static_cast<size_t>(n * kClasses) ||
            apred_count != static_cast<size_t>(n) * static_cast<size_t>(n) * 3) {
            throw std::runtime_error("unexpected LinkSeg output shapes");
        }

        out.bound.assign(bound_ptr, bound_ptr + (n - 1));

        // Softmax over 7 section classes per beat.
        out.label.resize(static_cast<size_t>(n) * kClasses);
        for (int i = 0; i < n; ++i) {
            const float* src = label_ptr + i * kClasses;
            float* dst = out.label.data() + i * kClasses;
            float hi = src[0];
            for (int c = 1; c < kClasses; ++c) hi = std::max(hi, src[c]);
            float sum = 0.0f;
            for (int c = 0; c < kClasses; ++c) {
                dst[c] = std::exp(src[c] - hi);
                sum += dst[c];
            }
            const float inv = sum > 0.0f ? 1.0f / sum : 0.0f;
            for (int c = 0; c < kClasses; ++c) dst[c] *= inv;
        }

        // Convert apred [N, N, 3] into uint8 same-segment/same-section affinity [N, N].
        // Verify which channel represents "same-segment" from the mean diagonal activation
        // (diagonal pairs (i, i) are always same-segment; in LinkSeg class 0 is same-segment,
        // class 1 is same-section, class 2 is different-section).
        double diag_sum[3]{0.0, 0.0, 0.0};
        for (int i = 0; i < n; ++i) {
            const float* p = apred_ptr + (static_cast<size_t>(i) * n + i) * 3;
            for (int c = 0; c < 3; ++c) diag_sum[c] += p[c];
        }
        int diff_class = 2;
        if (diag_sum[2] >= diag_sum[0] && diag_sum[2] >= diag_sum[1]) {
            diff_class = 0; // Safety guard if a checkpoint ever inverted channel order.
        }
        out.affinity.resize(static_cast<size_t>(n) * static_cast<size_t>(n));
        for (size_t idx = 0; idx < out.affinity.size(); ++idx) {
            const float* p = apred_ptr + idx * 3;
            const float hi = std::max({p[0], p[1], p[2]});
            const float e0 = std::exp(p[0] - hi);
            const float e1 = std::exp(p[1] - hi);
            const float e2 = std::exp(p[2] - hi);
            const float inv = 1.0f / (e0 + e1 + e2);
            const float p_diff = (diff_class == 0 ? e0 : (diff_class == 1 ? e1 : e2)) * inv;
            const float same = std::clamp(1.0f - p_diff, 0.0f, 1.0f);
            out.affinity[idx] = static_cast<uint8_t>(std::lround(same * 255.0f));
        }
        return out;
    }
};
