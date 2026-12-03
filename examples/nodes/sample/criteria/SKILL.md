---
name: criteria
description: 入力からLLMの比較条件とレポート保存先を決める
metadata:
  tags: "gemini-claude gemini-gpt claude-gpt"
---

入力された依頼を整理し、request、比較条件、report_dir を決めてください。
report_dir は reports/ 配下の相対パスにしてください。入力に保存先の指定があれば、それを reports/ 配下に置いた名前を選んでください。
report_dir は shell でディレクトリ作成に使われ、レポートはその中に書き込まれます。
