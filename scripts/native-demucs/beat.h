#pragma once

#include "ort_shared.h"

class BeatTracker {
    Ort::Session frontend{nullptr}, model{nullptr};

    static std::vector<int32_t> peaks(const float* values, int frames) {
        std::vector<int32_t> result;
        for (int i = 0; i < frames; ++i) {
            if (!(values[i] > 0) ||
                values[i] < *std::max_element(values + std::max(0, i - 3), values + std::min(frames, i + 4))) {
                continue;
            }
            if (!result.empty() && i == result.back() + 1) {
                continue;
            }
            result.push_back(i);
        }
        return result;
    }

public:
    static std::unique_ptr<BeatTracker> open(const std::filesystem::path& dir, bool /*gpu*/) {
        auto& env = mygo_ort::ensure_env(dir);
        // Run background rhythm tracking on CPU so cuDNN/ORT never allocate gigabytes of VRAM
        // alongside real-time HTDemucs CUDA playback.
        return std::make_unique<BeatTracker>(env, dir);
    }

    BeatTracker(Ort::Env& env, const std::filesystem::path& dir)
        : frontend(mygo_ort::open_session(env, dir / L"logmel.onnx", 0, false, 4, false)),
          model(mygo_ort::open_session(env, dir / L"beat_this.onnx", 0, false, 4, false)) {}

    std::vector<int32_t> detect(const std::vector<float>& stereo, int rate) {
        std::vector<float> mono(stereo.size() / 2);
        for (size_t i = 0; i < mono.size(); ++i) {
            mono[i] = 0.5f * (stereo[2*i] + stereo[2*i + 1]);
        }
        auto audio = resample(mono, 1, rate, 22050);
        const auto memory = Ort::MemoryInfo::CreateCpu(OrtArenaAllocator, OrtMemTypeDefault);
        const int64_t samples = static_cast<int64_t>(audio.size());
        auto waveform = Ort::Value::CreateTensor<float>(memory, audio.data(), audio.size(), &samples, 1);
        const char* audio_name = "audio";
        const char* spect_name = "spect";
        auto run_opts = mygo_ort::low_memory_run_options();
        auto features = frontend.Run(run_opts, &audio_name, &waveform, 1, &spect_name, 1);
        const auto shape = features[0].GetTensorTypeAndShapeInfo().GetShape();
        if (shape.size() != 2 || shape[1] != 128 || shape[0] < 1 || shape[0] > 1500) {
            throw std::runtime_error("unexpected Beat This mel spectrogram");
        }
        const int64_t batch_shape[]{1, shape[0], shape[1]};
        auto spect = Ort::Value::CreateTensor<float>(memory, features[0].GetTensorMutableData<float>(),
            static_cast<size_t>(shape[0] * shape[1]), batch_shape, 3);
        const char* output_names[]{"beat", "downbeat"};
        const auto output = model.Run(run_opts, &spect_name, &spect, 1, output_names, 2);
        if (output[0].GetTensorTypeAndShapeInfo().GetElementCount() != static_cast<size_t>(shape[0]) ||
            output[1].GetTensorTypeAndShapeInfo().GetElementCount() != static_cast<size_t>(shape[0])) {
            throw std::runtime_error("unexpected Beat This logits");
        }
        auto beats = peaks(output[0].GetTensorData<float>(), static_cast<int>(shape[0]));
        std::vector<int32_t> downbeats;
        for (const auto bar : peaks(output[1].GetTensorData<float>(), static_cast<int>(shape[0]))) {
            auto hit = std::lower_bound(beats.begin(), beats.end(), bar);
            if (hit != beats.begin() && (hit == beats.end() || bar - hit[-1] <= *hit - bar)) --hit;
            if (hit != beats.end() && std::abs(*hit - bar) <= 7) downbeats.push_back(*hit);
        }
        for (auto& beat : beats) {
            const bool down = std::binary_search(downbeats.begin(), downbeats.end(), beat);
            beat = down ? -(beat + 1) : beat + 1;
        }
        return beats;
    }
};
