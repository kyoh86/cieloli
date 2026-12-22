#!/usr/bin/env bash
set -euo pipefail

usage() {
    echo "使い方: $0 --login または $0 [--place 保存先.mp4|保存先.mka] 'YouTube の動画 URL'" >&2
    exit 2
}

target=
if [[ ${1:-} == --place ]]; then
    [[ $# == 3 && ( $2 == /*.mp4 || $2 == /*.mka ) ]] || usage
    target=$2
    shift 2
fi
[[ $# == 1 ]] || usage
export PATH="$PATH:$HOME/.local/bin:/snap/bin"
profile=${CIELOLI_FIREFOX_PROFILE:-"$HOME/cieloli-firefox"}
if [[ $1 == --login ]]; then
    if ! command -v firefox >/dev/null; then
        echo 'WSL に Firefox をインストールしてください（Ubuntu: sudo snap install firefox）。' >&2
        exit 1
    fi
    mkdir -p -m 700 -- "$profile"
    exec firefox --no-remote --profile "$profile" 'https://www.youtube.com/'
fi

url=$1
case "$url" in
    https://www.youtube.com/watch\?*|https://youtube.com/watch\?*|https://m.youtube.com/watch\?*)
        [[ ${url%%#*} =~ [?\&]v=([A-Za-z0-9_-]+)(\&|$) ]] || usage
        video_id=${BASH_REMATCH[1]} ;;
    https://youtu.be/?*|https://www.youtube.com/live/?*|https://www.youtube.com/shorts/?*)
        path=${url%%[?#]*}
        path=${path%/}
        video_id=${path##*/}
        [[ $video_id =~ ^[A-Za-z0-9_-]+$ ]] || usage ;;
    *) usage ;;
esac

if [[ ! -s "$profile/cookies.sqlite" ]]; then
    echo "先に $0 --login を実行し、YouTube に kyoh86 でログインして Firefox を閉じてください。" >&2
    exit 1
fi

cd -- "$(dirname -- "$0")"
lock_dir=".cieloli/youtube/$video_id"
mkdir -p -- "$lock_dir"
exec {lock}<"$lock_dir"
flock "$lock"

download() {
    mise exec -- env -u OPENAI_API_KEY yt-dlp \
        --ignore-config \
        --cookies-from-browser "firefox:$profile" \
        --remote-components ejs:github \
        --no-playlist \
        --no-overwrites \
        "$@" -- "$url"
}

download_video() {
    download -S 'res,fps,vcodec:h264,acodec:aac' \
        --merge-output-format mp4 --remux-video mp4 "$@"
}

download_audio() {
    local attempt rc message
    local -a check=()
    for attempt in 1 2 3; do
        # A transiently incomplete format list needs a fresh extraction.
        # Keep progress on stdout (fd 3) and inspect only yt-dlp's stderr.
        rc=0
        message=$(download -f ba -S 'acodec:aac' --remux-video mka \
            --newline --progress-delta 10 \
            "${check[@]}" "$@" 2>&1 >&3) || rc=$?
        if [[ -n $message ]]; then
            printf '%s\n' "$message" >&2
        fi
        if (( rc == 0 )) || [[ $message != *'Requested format is not available'* ]]; then
            return "$rc"
        fi
        if (( attempt == 3 )); then
            echo "音声単独の形式を選べませんでした。映像は取得せず中断します ($video_id)。" >&2
            return "$rc"
        fi
        echo "音声形式の一覧を再取得し、利用できる音声を確認します（再試行 $attempt/2）。" >&2
        sleep "$((attempt * 2))"
        check=(--check-formats)
    done
} 3>&1

if [[ -n $target ]]; then
    if [[ -e $target || -L $target ]]; then
        echo "保存先が既にあります: $target" >&2
        exit 1
    fi
    # Keep partial downloads on the destination volume, outside the library index.
    staging="${target%/*}/.cieloli-downloads"
    mkdir -p -- "$staging"
    placement=(--abort-on-unavailable-fragments -P "$staging" -o '%(id)s.%(ext)s')
    if [[ $target == *.mka ]]; then
        # Accept only audio-only streams. Matroska can store AAC or Opus without re-encoding.
        download_audio "${placement[@]}"
    else
        download_video -f 'bv[height<=1080]+ba/b[height<=1080]' "${placement[@]}"
    fi
    source_file="$staging/$video_id.${target##*.}"
    streams=$(ffprobe -v error -show_entries stream=codec_type -of csv=p=0 "$source_file")
    if [[ $target == *.mka && ( $streams != *audio* || $streams == *video* ) ]]; then
        echo "音声のみのファイルではありません: $source_file" >&2
        exit 1
    elif [[ $target == *.mp4 && ( $streams != *video* || $streams != *audio* ) ]]; then
        echo "映像と音声が揃っていません: $source_file" >&2
        exit 1
    fi
    mv -nT -- "$source_file" "$target"
    if [[ -e $source_file ]]; then
        echo "保存先を上書きせず中断しました: $target" >&2
        exit 1
    fi
    exit 0
fi

mkdir -p -- premiere
work=$(mktemp -d -- premiere/.convert.XXXXXXXX)
trap 'rm -rf -- "$work"' EXIT
download_video -f 'bv[height=1080]+ba/b[height=1080]' \
    --print-to-file after_move:filepath "$work/download.path"

source_file=$(<"$work/download.path")
output="premiere/${source_file##*/}"
if [[ -s "$output" && ! "$source_file" -nt "$output" ]]; then
    printf 'Premiere 用 MP4: %s\n' "$PWD/$output"
    exit 0
fi

video=$(ffprobe -v error -select_streams v:0 -show_entries stream=codec_name,pix_fmt -of csv=p=0 "$source_file")
audio=$(ffprobe -v error -select_streams a:0 -show_entries stream=codec_name,sample_rate -of csv=p=0 "$source_file")
video_args=(-c:v copy)
audio_args=(-c:a copy)
if [[ $video != h264,yuv420p ]]; then
    video_args=(-c:v h264_nvenc -preset p5 -rc vbr -cq 18 -b:v 0)
    if ffmpeg -nostdin -v error -i "$source_file" -map 0:v:0 -frames:v 1 \
        "${video_args[@]}" -pix_fmt yuv420p -f null -; then
        echo '映像を GPU（NVIDIA NVENC）で H.264 に変換します。' >&2
    else
        echo 'NVENC を開始できないため、映像を CPU（libx264）で H.264 に変換します。' >&2
        video_args=(-c:v libx264 -preset fast -crf 18)
    fi
    video_args+=(-pix_fmt yuv420p -fps_mode:v passthrough)
fi
if [[ $audio != aac,44100 ]]; then
    audio_args=(-c:a aac -ar 44100 -b:a 192k)
fi

ffmpeg -nostdin -hide_banner -loglevel warning -stats -xerror -n -i "$source_file" \
    -map 0:v:0 -map 0:a:0 "${video_args[@]}" "${audio_args[@]}" \
    -tag:v avc1 -movflags +faststart "$work/output.mp4"
mv -fT -- "$work/output.mp4" "$output"
printf 'Premiere 用 MP4: %s\n' "$PWD/$output"
