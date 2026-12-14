// Run the pinned two-speaker Conv-TasNet on one mono float32 excerpt.
// stdout contains two contiguous float32 waveforms in model output order.
#include "onnxruntime_c_api.h"
#include <stdio.h>
#include <stdlib.h>

static const OrtApi *ort;

static void check(OrtStatus *status) {
    if (status) {
        fprintf(stderr, "%s\n", ort->GetErrorMessage(status));
        exit(1);
    }
}

int main(int argc, char **argv) {
    if (argc != 3) return 1;
    int samples = atoi(argv[2]);
    if (samples < 16000 || samples > 8 * 16000) return 1;
    float *audio = malloc((size_t)samples * sizeof(float));
    if (!audio || fread(audio, sizeof(float), samples, stdin) != (size_t)samples) return 1;
    ort = OrtGetApiBase()->GetApi(ORT_API_VERSION);
    if (!ort) return 1;
    OrtEnv *env;
    OrtSessionOptions *options;
    OrtSession *session;
    OrtMemoryInfo *memory;
    check(ort->CreateEnv(ORT_LOGGING_LEVEL_ERROR, "cieloli-separate", &env));
    check(ort->CreateSessionOptions(&options));
    check(ort->SetIntraOpNumThreads(options, 4));
    check(ort->CreateSession(env, argv[1], options, &session));
    check(ort->CreateCpuMemoryInfo(OrtArenaAllocator, OrtMemTypeDefault, &memory));
    int64_t shape[] = {1, samples};
    OrtValue *input, *output = NULL;
    check(ort->CreateTensorWithDataAsOrtValue(memory, audio, samples * sizeof(float),
        shape, 2, ONNX_TENSOR_ELEMENT_DATA_TYPE_FLOAT, &input));
    const char *inputs[] = {"mixture"};
    OrtAllocator *allocator;
    char *output_name;
    check(ort->GetAllocatorWithDefaultOptions(&allocator));
    check(ort->SessionGetOutputName(session, 0, allocator, &output_name));
    const char *outputs[] = {output_name};
    const OrtValue *values[] = {input};
    check(ort->Run(session, NULL, inputs, values, 1, outputs, 1, &output));
    OrtTensorTypeAndShapeInfo *info;
    size_t rank;
    int64_t dims[3];
    check(ort->GetTensorTypeAndShape(output, &info));
    check(ort->GetDimensionsCount(info, &rank));
    if (rank != 3) return 1;
    check(ort->GetDimensions(info, dims, 3));
    if (dims[0] != 1 || dims[1] != 2 || dims[2] != samples) return 1;
    float *tracks;
    check(ort->GetTensorMutableData(output, (void **)&tracks));
    size_t count = 2 * (size_t)samples;
    return fwrite(tracks, sizeof(float), count, stdout) != count || fflush(stdout) != 0;
}
