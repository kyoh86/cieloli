# cieloli

配信動画の編集と、配信アーカイブ一覧の管理に使う2つのツール。Goコマンドの実行例はいずれも、リポジトリのルートで `go run` を使う。

- **cieloli-clips** は、元動画を文字起こしし、映像で話者を確認して、選んだ章をPremiere Pro用のタイムラインと字幕に書き出す。WebとCLIで同じ配信ライブラリを操作できる。[セットアップと使い方](cmd/cieloli-clips/README.md)
- **cielolivt-sync** は、Twitch・YouTubeの配信情報をローカルの台帳に保存し、月別のatwiki表を出力する。[同期と出力の手順](cmd/cielolivt-sync/README.md)

## YouTube の元動画を保存する

WSL の Firefox、mise でインストールした `yt-dlp`、`ffmpeg` と `ffprobe` を使う。Ubuntu で Firefox が未導入なら `sudo snap install firefox` でインストールする。初回は次のコマンドで専用の Firefox プロファイル（`~/cieloli-firefox`）を開き、YouTube に **kyoh86** でログインしてウィンドウを閉じる。既にログイン済みの WSL の Firefox を使う場合は、`CIELOLI_FIREFOX_PROFILE` にそのプロファイルの絶対パスを指定できる。

```sh
./download-youtube.sh --login
```

以後は動画 URL を引用符で囲んで渡す。`list=` 付きの動画 URL でも指定した 1 本だけを取得する。実行ごとに Firefox の現在の Cookie を読み、ログインの有効期限が切れたら同じ `--login` で入り直す。

```sh
./download-youtube.sh 'https://www.youtube.com/watch?v=OmjbuGKVcfI&list=PLzVKcE8l663ZkkZShsuQY1rYMjoqhWPp9'
```

Premiere に読み込むファイルは、リポジトリ直下の `premiere/` にできる。映像は 1080p の H.264（8-bit、4:2:0）、音声は AAC（44.1 kHz）。元のフレームレートを保ち、条件に合う映像や音声はそのままコピーする。ダウンロードした元の MP4 はリポジトリ直下に残る。変換を中断した場合は同じ URL で再実行できる。

映像の再エンコードには NVIDIA GPU の NVENC を優先する。最初の 1 フレームで動作を確認し、使えない場合は CPU の `libx264` を使う。変換開始時に使うエンコーダーを表示する。
