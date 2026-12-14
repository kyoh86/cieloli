# cieloli

配信動画の編集と、配信アーカイブ一覧の管理に使う2つのツール。Goコマンドの実行例はいずれも、リポジトリのルートで `go run` を使う。

- **cieloli-clips** は、元動画を文字起こしし、映像で話者を確認して、選んだ章をPremiere Pro用のタイムラインと字幕に書き出す。WebとCLIで同じ配信ライブラリを操作できる。[セットアップと使い方](cmd/cieloli-clips/README.md)
- **cielolivt-sync** は、Twitch・YouTubeの配信情報をローカルの台帳に保存し、月別のatwiki表を出力する。[同期と出力の手順](cmd/cielolivt-sync/README.md)
