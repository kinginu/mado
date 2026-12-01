---
status: 検証中
period: 2026-10 〜 2027-03
tags: [project, storage, 移植]
aliases: [DeltaFS port, DeltaFS 移植]
owner: me
---
# DeltaFS 移植計画

DeltaFS のログ構造メタデータ層を，自前のオブジェクトストア上に移植する計画である．元論文が保証するクラッシュ一貫性と順序の性質を，移植先でも同じ強さで保つことを目標にする．

## 目的とスコープ

- 元論文の **書き込み順序の保証** を移植先で再現する
- メタデータ操作のスループットを現行比 3 倍以上にする
- スコープ外: 分散トランザクション，ホットスペアの自動切り替え

範囲の詳細は [[キャッシュ一貫性#スヌープ方式|一貫性のメモ]] の考え方を下敷きにする．

## 元論文の保証とその実現手段

元論文は次の 3 つを保証すると主張する[^paper]．

1. 各クライアントのメタデータ更新は，発行順に永続化される
2. クラッシュ後の回復は，最後に完了したエポックの状態に戻る
3. 読み取りは，自分の書き込みを必ず観測する（read-your-writes）

これらは $W_i \prec W_{i+1}$ を各クライアント内で守ることと，エポック境界での `fsync` によって実現されている．

## 対応物

元の実装と移植先の部品の対応を表にまとめる．見出し行が空の表は，元のノートの書き方のまま残している．

| | | |
|---|---|---|
| ログ | `deltafs::Log` | `obj::AppendStream` |
| マニフェスト | `deltafs::Manifest` | `obj::Catalog` |
| エポック | `Epoch` | `Generation` |

| 元の部品 | 移植先 | 備考 |
|---|---|---|
| LevelDB 互換 SST | Parquet 断片 | 圧縮率は要計測 |
| RPC 層 | gRPC | ストリーミング必須 |

## 移植設計案

追記ストリームの上にエポック単位のコミットを重ねる．擬似コードは次のとおり．

```cpp
// Commit one epoch: data first, then the catalog entry that publishes it.
Status CommitEpoch(Epoch e, AppendStream& log, Catalog& cat) {
  for (auto& rec : e.records()) {
    RETURN_IF_ERROR(log.Append(rec));      // W_i
  }
  RETURN_IF_ERROR(log.Sync());             // barrier before publication
  return cat.Publish(e.id(), log.Tail());  // W_{i+1} observes all W_i
}
```

> [!warning] 未確定
> `log.Sync()` が移植先で本当に永続化を意味するかは未確認である．

## WAR と順序の前提

順序の保証は次の因果の連鎖に依存している．どれか 1 つが崩れると保証全体が成り立たない．

1. クライアントはエポック $e$ の書き込みをすべて送ってから `Publish` を呼ぶ
2. ストレージは `Sync` が返った時点でそれ以前の追記を永続化している
3. したがって `Publish` が見えた読み手は，エポック $e$ の全データを読める
4. 読み手が古いカタログを読み続ける WAR（write-after-read）競合は，世代番号の単調増加で検出する

## リスクと未確認事項

| リスク | 影響 | 確度 | 対策 | 担当 | 期限 | 状態 |
|---|---|---|---|---|---|---|
| `Sync` の意味が弱い | 回復後にデータ欠落 | 中 | フォールト注入試験 | me | M2 | 未着手 |
| 世代番号の巻き戻り | WAR 競合を見逃す | 低 | 64 ビット化 | me | M1 | 対応済 |
| Parquet の小書き込み | スループット不足 | 高 | バッファリング | — | M3 | 調査中 |
| gRPC のストリーム上限 | 接続切断 | 中 | 再接続と再送 | — | M4 | 未着手 |

## 検証計画とマイルストーン

1. M0: 環境構築
   - 合格条件: 元実装のベンチマークが手元で再現できる
2. M1: ログ層の移植
   - 合格条件: 単一クライアントで書き込み順序が保たれる
   - 合格条件: 世代番号が 64 ビットで単調増加する
3. M2: クラッシュ回復
   - 合格条件: フォールト注入 1000 回で欠落ゼロ
4. M3: スループット
   - 合格条件: メタデータ操作が現行比 3 倍
5. M4: 多クライアント
   - 合格条件: 16 クライアントで read-your-writes が破れない
6. M5: 本番移行
   - 合格条件: 1 週間のシャドー運用で差分ゼロ

## 参照

- 元論文 [DeltaFS: A Scalable No-Ground-Truth Filesystem](https://arxiv.org/abs/2007.02456)
- 回復手順の不具合 [deltafs/deltafs#112](https://github.com/deltafs/deltafs/issues/112)
- 順序保証の議論 https://github.com/deltafs/deltafs/issues/87
- エポック境界の修正 [PR](https://github.com/deltafs/deltafs/pull/140)
- 移植先のドキュメント [Object Store API](https://docs.example.org/objstore/api.html)
- 設計を議論したチャット https://chat.example.com/share/7f3c2a91
- 論文 PDF ![[paper.pdf]]

[^paper]: 論文の第 4 節「Consistency」による．
