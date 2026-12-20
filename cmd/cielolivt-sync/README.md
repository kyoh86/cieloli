# cielolivt-sync

Twitchの配信日とYouTubeアーカイブのリンクをローカルの台帳にまとめ、atwikiに貼り付けられる月別の表を出力する。

## 同期する

リポジトリのルートで実行する。既定の台帳は `cielolivt-streams.json`。別の台帳を使う場合は `-state` でパスを指定する。

```sh
go run ./cmd/cielolivt-sync -out season2.atwiki
```

Twitch VODの配信日は日本時間で保存する。同じ話数のYouTubeアーカイブが公開されると、配信日を保持したままリンクを更新する。日付が分からない配信は `yyyy/mm/dd` と表示する。既存のatwiki表から日付とリンクを取り込むには `-seed-atwiki current.atwiki` を指定する。

チャンネルの動画一覧に出てこない回は、再生リストを指定して台帳に追加できる。リストに含まれない既存の配信も台帳に残る。`list=` 付きの動画URLも使える。

```sh
go run ./cmd/cielolivt-sync -twitch=false -youtube-url 'https://www.youtube.com/playlist?list=PLzVKcE8l663ZkkZShsuQY1rYMjoqhWPp9' -out season2.atwiki
```

同じタイトルの `#11` と `#11-②` は `ep:011:part:01` と `ep:011:part:02` として区別する。`#171.5` は独立した配信として `ep:171.5` に保存する。

## 取得範囲を変える

`-youtube=false` でTwitchのみ、`-twitch=false` でYouTubeのみを同期する。`-youtube-pages` はYouTubeの取得ページ数、`-twitch-limit` はTwitchの取得件数の上限。全オプションは `go run ./cmd/cielolivt-sync -h` で確認できる。
