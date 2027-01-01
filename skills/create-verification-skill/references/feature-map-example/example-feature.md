# <功能名>

<功能名> 让用户从〈入口 A〉/〈入口 B〉完成〈核心行为〉，并能从第二个用户可见视角确认结果。

## Sub-features

- `id-open` —— 从每个入口打开〈操作面〉。
- `id-save` —— 持久化〈关键字段〉。
- `id-cancel` —— 丢弃未完成的草稿。
- `id-cli` —— 从终端创建同样形态的结果。

## How to get to it (user POV)

- 点〈界面按钮〉。
- 焦点不在可编辑字段时按〈快捷键〉。
- 终端跑 `<cli> <subcommand> --<flag> <value>`。

## Driving it with control-<app>

Preconditions:

- `<app>` 在 `http://127.0.0.1:<port>` 健康。
- `control-<app> doctor` 报出预期的 URL 与数据目录。

- **打开入口。** 点〈按钮〉。跑 `control-<app> browser click --role button --name "<按钮>"`。〈操作面〉出现、焦点落在〈输入框〉。
- **录入内容。** 填值。跑 `control-<app> browser fill --role textbox --name "<字段>" --value "<值>"`。〈提交按钮〉变为可用。
- **提交。** 点〈提交〉。跑 `control-<app> browser click --role button --name "<提交>"`。状态 `<已保存>` 出现、标题读作 `<值>`。
- **确认持久化。** 回到列表重开。跑 `control-<app> browser click --role link --name "<列表>"` 再点 `<值>`。编辑器显示已存值。
- **取消草稿。** 开新、输入、点取消。跑 `<fill>` + `control-<app> browser click --role button --name "Cancel"`。列表回来且没有该草稿链接。
- **CLI 入口。** 终端再建一条。跑 `control-<app> cli -- <cli> <subcommand> --<flag> "<值>" --format json`。退出码 `0`、stdout 含新 ID。
- **证明。** 二次读回。跑 `control-<app> browser snapshot --aria --path artifacts/<feature>/list.aria.txt` 与 `control-<app> browser screenshot --path artifacts/<feature>/list.png`。产物含 `<值>`。

## Gotchas

- 输入框聚焦时按快捷键会输入字符而不是打开新入口。
- 保存成功状态本身不算证明——要从列表重开确认。
- cleanup 删 fixture 数据，但保留其证明产物。
