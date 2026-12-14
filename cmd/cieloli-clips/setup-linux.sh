#!/bin/sh
# Download the tested CPU runtime and model weights. Run from the repository root.
set -eu
if [ "$(uname -sm)" != "Linux x86_64" ]; then
    echo "This setup targets x86-64 Linux (including WSL)." >&2
    exit 1
fi
dest=${CIELOLI_RUNTIME:-.cieloli/runtime}
mkdir -p "$dest"
work=$(mktemp -d "$dest/.setup.XXXXXXXX")
trap 'rm -rf "$work"' EXIT
fetch() {
    echo "Downloading $1" >&2
    curl --fail --location --silent --show-error --retry 3 --retry-all-errors --output "$work/$1" "$2"
    echo "$3  $work/$1" | sha256sum --check --status
}

build_cli() {
    mkdir -p .cieloli/lib
    go build -ldflags '-extldflags=-Wl,-rpath,$ORIGIN/lib' -o .cieloli/cieloli-clips ./cmd/cieloli-clips
    sherpa_dir=$(go list -m -f '{{.Dir}}' github.com/k2-fsa/sherpa-onnx-go-linux/v2)
    for so in libsherpa-onnx-c-api.so libonnxruntime.so; do
        cp "$sherpa_dir/lib/x86_64-unknown-linux-gnu/$so" "$work/$so"
        mv -f "$work/$so" ".cieloli/lib/$so"
    done
}

install_separator() {
    fetch separator.onnx "https://huggingface.co/iamdgarcia/ConvTasNet_Libri2Mix_sepnoisy_16k-onnx/resolve/da34e6715813c8825f2b238977b35ebdf21e3c7e/convtasnet_sepnoisy_16k.onnx" 3fa85c7bb2537ced4bb7acb2ea91255c7d6b222fd3d0fae5088e8a3999a963fd
    fetch onnxruntime_c_api.h "https://raw.githubusercontent.com/microsoft/onnxruntime/v1.17.3/include/onnxruntime/core/session/onnxruntime_c_api.h" 7e47eb78563da119f740dc0ddfda96800e779e0bcbd169a9a49e9c10746c4cd5
    sherpa_dir=$(go list -m -f '{{.Dir}}' github.com/k2-fsa/sherpa-onnx-go-linux/v2)
    lib="$sherpa_dir/lib/x86_64-unknown-linux-gnu"
    cc -O2 -Wall -Wextra -I"$work" cmd/cieloli-clips/native/separate.c -L"$lib" '-Wl,-rpath,$ORIGIN' -lonnxruntime -o "$work/separate"
    cp "$lib/libonnxruntime.so" "$work/libonnxruntime.so"
    mkdir -p "$dest/separation"
    mv "$work/libonnxruntime.so" "$work/separator.onnx" "$work/separate" "$dest/separation/"
}

install_nemotron() {
    cuda_dir="$dest/cuda13"
    lib="$cuda_dir/crispasr"
    if [ ! -f "$lib/libggml-cuda.so" ]; then
        echo "Install the CUDA runtime with --add-cuda13 first." >&2
        exit 1
    fi
    model=Nemotron-3-Diarization.q8_0.gguf
    fetch "$model" "https://huggingface.co/nvidia/Nemotron-3-Diarization/resolve/52a432672732425e4c19765b9fec9b5810e6f4ba/$model" 08456d9e22cd9a323c0364d98375f3746d6e68507ebb705cd46438c534c7a3a1
    fetch nemotron3_diar.h "https://raw.githubusercontent.com/CrispStrobe/CrispASR/v0.8.57/src/nemotron3_diar.h" f7422a61c300f5a7e7b83d611c646b9ac4e8ce5ad0b329dd007848d41dd0899d
    cc -O2 -Wall -Wextra -I"$work" cmd/cieloli-clips/native/nemotron.c -L"$lib" \
        -Wl,-rpath-link,"$lib" '-Wl,-rpath,$ORIGIN/crispasr' -l:libcrispasr.so.1 -l:libggml.so.1 -o "$work/nemotron-diarize"
    mv "$work/$model" "$work/nemotron-diarize" "$cuda_dir/"
    build_cli
}

case "$#:${1:-}" in
    1:--add-separation)
        install_separator
        exit 0
        ;;
    1:--add-nemotron)
        install_nemotron
        exit 0
        ;;
    1:--add-2b)
        file=cohere-transcribe-2-q4_k.gguf
        fetch "$file" "https://huggingface.co/cstr/cohere-transcribe-2.0-GGUF/resolve/22225efed010d41d55c7b6e188111088fab07be4/$file" 1d20179c4e6a1025b88be8b688e0fd3889064d81e78ba035c5dc9d1e1a722960
        mv "$work/$file" "$dest/$file"
        echo "Ready: $dest/$file"
        exit 0
        ;;
    1:--add-cuda13)
        package=crispasr-linux-x86_64-cuda13
        fetch "$package.tar.gz" "https://github.com/CrispStrobe/CrispASR/releases/download/v0.8.57/$package.tar.gz" 5ca80bb806a99a6de372701625466b38efa67a14af3f33e778cb02e863945919
        tar -xzf "$work/$package.tar.gz" -C "$work"
        mkdir -p "$dest/cuda13/crispasr"
        cp -a "$work/$package/." "$dest/cuda13/crispasr/"
        for file in nano.gguf cohere-transcribe-2-q4_k.gguf silero.bin segmentation.onnx embedding.onnx; do
            ln -sfn "../$file" "$dest/cuda13/$file"
        done
        install_nemotron
        echo "Ready: analyze -runtime $dest/cuda13"
        exit 0
        ;;
    0:) ;;
    *) echo "usage: $0 [--add-2b|--add-cuda13|--add-nemotron|--add-separation]" >&2; exit 2 ;;
esac

release=https://github.com/CrispStrobe/CrispASR/releases/download/v0.8.57
sherpa=https://github.com/k2-fsa/sherpa-onnx/releases/download
cohere=https://huggingface.co/cstr/cohere-transcribe-2.0-nano-GGUF/resolve/3288e3c84a0c6deb017035da4ff25406c2874f4e
fetch crispasr.tar.gz "$release/crispasr-linux-x86_64.tar.gz" fbe7f34ce647eb0c76e020bc2295c37d17ae8f166a3a9f009c16877aaec838d4
fetch nano.gguf "$cohere/cohere-transcribe-2-nano-q4_k.gguf" 8371a9b6f043166d2775094de78bf070f949959abb5739be247c5300b8deb3b6
fetch silero.bin "https://huggingface.co/ggml-org/whisper-vad/resolve/9ffd54a1e1ee413ddf265af9913beaf518d1639b/ggml-silero-v6.2.0.bin" 2aa269b785eeb53a82983a20501ddf7c1d9c48e33ab63a41391ac6c9f7fb6987
fetch segmentation.tar.bz2 "$sherpa/speaker-segmentation-models/sherpa-onnx-pyannote-segmentation-3-0.tar.bz2" 24615ee884c897d9d2ba09bb4d30da6bb1b15e685065962db5b02e76e4996488
fetch embedding.onnx "$sherpa/speaker-recongition-models/wespeaker_en_voxceleb_resnet34_LM.onnx" ce2c5db3fb2c438f1d58de35577c951bc27ea0d41ef74968de4a480a1a59e39b
tar -xzf "$work/crispasr.tar.gz" -C "$work"
tar -xjf "$work/segmentation.tar.bz2" -C "$work" sherpa-onnx-pyannote-segmentation-3-0/model.onnx sherpa-onnx-pyannote-segmentation-3-0/LICENSE
mkdir -p "$dest/crispasr"
cp -a "$work/crispasr-linux-x86_64/." "$dest/crispasr/"
mv "$work/sherpa-onnx-pyannote-segmentation-3-0/model.onnx" "$dest/segmentation.onnx"
mv "$work/sherpa-onnx-pyannote-segmentation-3-0/LICENSE" "$dest/segmentation-LICENSE"
mv "$work/nano.gguf" "$work/silero.bin" "$work/embedding.onnx" "$dest/"
install_separator
build_cli
echo "Ready: .cieloli/cieloli-clips"
