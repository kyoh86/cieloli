// Adapter for the pinned CrispASR C ABI. stdin is a 16 kHz mono float32 block.
// stdout is one byte per 10 ms, with one activity bit per local speaker.
#include "nemotron3_diar.h"
#include <math.h>
#include <stdio.h>
#include <stdlib.h>

void ggml_backend_load_all_from_path(const char *dir);
struct ggml_backend_device *ggml_backend_dev_by_name(const char *name);

int main(int argc, char **argv) {
    if (argc != 5) return 1;
    const int samples = atoi(argv[3]);
    const int threads = atoi(argv[4]);
    if (samples <= 0 || samples > 16000 * 300 || threads < 1) return 1;
    ggml_backend_load_all_from_path(argv[1]);
    if (!ggml_backend_dev_by_name("CUDA0")) {
        fprintf(stderr, "Nemotron requires a CUDA device and the CUDA 13 libraries\n");
        return 1;
    }
    struct nemotron3_diar_params params = nemotron3_diar_default_params();
    params.use_gpu = true;
    params.n_threads = threads;
    params.verbosity = 1;
    struct nemotron3_diar_context *ctx = nemotron3_diar_init_from_file(argv[2], params);
    if (!ctx) return 1;
    float *pcm = malloc((size_t)samples * sizeof(*pcm));
    if (!pcm || fread(pcm, sizeof(*pcm), samples, stdin) != (size_t)samples) return 1;
    int rows = 0, speakers = 0;
    float *scores = nemotron3_diar_probs(ctx, pcm, samples, &rows, &speakers);
    const int frames = nemotron3_diar_n_valid_frames(ctx, samples);
    if (!scores || speakers != 8 || frames < 0 || frames > rows) return 1;
    for (int t = 0; t < frames; t++) {
        int mask = 0;
        for (int s = 0; s < speakers; s++) {
            float score = scores[t * speakers + s];
            if (!isfinite(score)) return 1;
            if (score > 0.5f) mask |= 1 << s;
        }
        if (putchar(mask) == EOF) return 1;
    }
    free(scores);
    free(pcm);
    nemotron3_diar_free(ctx);
    return fflush(stdout) == EOF;
}
