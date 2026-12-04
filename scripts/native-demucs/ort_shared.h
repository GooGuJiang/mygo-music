#pragma once

#define ORT_API_MANUAL_INIT
#include <onnxruntime_cxx_api.h>

#include <cmath>
#include <cstdint>
#include <filesystem>
#include <memory>
#include <numbers>
#include <stdexcept>
#include <string>
#include <vector>

namespace mygo_ort {

constexpr int kResLinkSegOnnx = 101;
constexpr int kResChordNetOnnx = 102;
constexpr int kResCqtPlanBin = 103;

struct ResourceSpan {
    const void* data = nullptr;
    size_t size = 0;
    bool empty() const { return !data || size == 0; }
};

inline ResourceSpan load_embedded_resource(int id) {
    HMODULE module = GetModuleHandleW(nullptr);
    if (!module) return {};
    HRSRC res = FindResourceW(module, MAKEINTRESOURCEW(id), MAKEINTRESOURCEW(10));
    if (!res) return {};
    HGLOBAL loaded = LoadResource(module, res);
    if (!loaded) return {};
    const void* ptr = LockResource(loaded);
    const DWORD bytes = SizeofResource(module, res);
    if (!ptr || bytes == 0) return {};
    return {ptr, static_cast<size_t>(bytes)};
}

inline Ort::Env& ensure_env(const std::filesystem::path& dir) {
    static bool initialized = false;
    static std::unique_ptr<Ort::Env> env;
    if (!initialized) {
        const auto library = LoadLibraryExW((dir / L"onnxruntime.dll").c_str(), nullptr,
            LOAD_LIBRARY_SEARCH_DLL_LOAD_DIR | LOAD_LIBRARY_SEARCH_SYSTEM32 | LOAD_LIBRARY_SEARCH_USER_DIRS);
        if (!library) throw std::runtime_error("could not load ONNX Runtime");
        using GetApiBase = const OrtApiBase* (ORT_API_CALL*)();
        const auto get_api = reinterpret_cast<GetApiBase>(GetProcAddress(library, "OrtGetApiBase"));
        const auto api = get_api ? get_api()->GetApi(ORT_API_VERSION) : nullptr;
        if (!api) throw std::runtime_error("incompatible ONNX Runtime");
        Ort::InitApi(api);
        env = std::make_unique<Ort::Env>(ORT_LOGGING_LEVEL_ERROR, "mygo-automix");
        initialized = true;
    }
    return *env;
}

inline Ort::Session open_session(
    Ort::Env& env,
    const std::filesystem::path& disk_path,
    int resource_id,
    bool gpu,
    int cpu_threads,
    bool require_cuda) {
    auto build_options = [&](bool use_gpu) {
        Ort::SessionOptions options;
        options.SetIntraOpNumThreads(cpu_threads);
        options.SetInterOpNumThreads(1);
        options.SetGraphOptimizationLevel(GraphOptimizationLevel::ORT_ENABLE_ALL);
        options.DisableMemPattern();
        if (use_gpu) {
            options.AddConfigEntry("session.record_ep_graph_assignment_info", "1");
            OrtCUDAProviderOptions cuda{};
            cuda.cudnn_conv_algo_search = OrtCudnnConvAlgoSearchDefault;
            cuda.arena_extend_strategy = 1; // kSameAsRequested: never double-allocate VRAM
            cuda.gpu_mem_limit = 128ULL * 1024 * 1024;
            options.AppendExecutionProvider_CUDA(cuda);
        }
        return options;
    };

    const bool has_disk = !disk_path.empty() && std::filesystem::exists(disk_path);
    const auto res = has_disk ? ResourceSpan{} : load_embedded_resource(resource_id);
    if (!has_disk && res.empty()) {
        throw std::runtime_error("missing ONNX model asset");
    }

    auto create = [&](bool use_gpu) {
        auto options = build_options(use_gpu);
        Ort::Session session = has_disk
            ? Ort::Session(env, disk_path.c_str(), options)
            : Ort::Session(env, res.data, res.size, options);
        if (use_gpu && require_cuda) {
            const auto graphs = session.GetEpGraphAssignmentInfo();
            if (std::none_of(graphs.begin(), graphs.end(), [](const auto& graph) {
                return graph.GetEpName() == "CUDAExecutionProvider" && !graph.GetNodes().empty();
            })) {
                throw std::runtime_error("ONNX model was not assigned to CUDA");
            }
        }
        return session;
    };

    if (gpu && !require_cuda) {
        try {
            return create(true);
        } catch (...) {
            return create(false);
        }
    }
    return create(gpu);
}

inline Ort::RunOptions low_memory_run_options() {
    Ort::RunOptions opts;
    opts.AddConfigEntry("memory.enable_memory_arena_shrinkage", "cpu:0");
    return opts;
}

// In-place radix-2 Cooley-Tukey FFT on interleaved complex float buffer [re0, im0, re1, im1, ...].
inline void fft_radix2_inplace(float* buf, int n) {
    for (int i = 1, j = 0; i < n; ++i) {
        int bit = n >> 1;
        for (; j & bit; bit >>= 1) {
            j ^= bit;
        }
        j ^= bit;
        if (i < j) {
            std::swap(buf[2 * i], buf[2 * j]);
            std::swap(buf[2 * i + 1], buf[2 * j + 1]);
        }
    }
    for (int len = 2; len <= n; len <<= 1) {
        const double ang = -2.0 * std::numbers::pi / static_cast<double>(len);
        const float wlen_re = static_cast<float>(std::cos(ang));
        const float wlen_im = static_cast<float>(std::sin(ang));
        const int half = len >> 1;
        for (int i = 0; i < n; i += len) {
            float w_re = 1.0f;
            float w_im = 0.0f;
            for (int j = 0; j < half; ++j) {
                const int u = 2 * (i + j);
                const int v = 2 * (i + j + half);
                const float u_re = buf[u];
                const float u_im = buf[u + 1];
                const float v_re = buf[v] * w_re - buf[v + 1] * w_im;
                const float v_im = buf[v] * w_im + buf[v + 1] * w_re;
                buf[u] = u_re + v_re;
                buf[u + 1] = u_im + v_im;
                buf[v] = u_re - v_re;
                buf[v + 1] = u_im - v_im;
                const float next_re = w_re * wlen_re - w_im * wlen_im;
                w_im = w_re * wlen_im + w_im * wlen_re;
                w_re = next_re;
            }
        }
    }
}

} // namespace mygo_ort
