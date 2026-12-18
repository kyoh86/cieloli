#!/usr/bin/env bash
set -euo pipefail

usage() {
    echo "使い方: $0 --login または $0 'YouTube の動画 URL'" >&2
    exit 2
}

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
mkdir -p -- "$lock_dir" premiere
exec {lock}<"$lock_dir"
flock "$lock"

work=$(mktemp -d -- premiere/.convert.XXXXXXXX)
trap 'rm -rf -- "$work"' EXIT
mise exec -- yt-dlp \
    --ignore-config \
    --cookies-from-browser "firefox:$profile" \
    --remote-components ejs:github \
    --no-playlist \
    --no-overwrites \
    -f 'bv[height=1080]+ba/b[height=1080]' \
    -S 'res,fps,vcodec:h264,acodec:aac' \
    --merge-output-format mp4 \
    --remux-video mp4 \
    --print-to-file after_move:filepath "$work/download.path" \
    -- "$url"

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
