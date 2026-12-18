---
name: feishu
description: 通过 `feishu` 命令行工具操作飞书（Lark）：发消息/图片/文件、读写云文档、云空间、日历、多维表格、任务、通讯录等。用户提到飞书、文档、云空间、日历、多维表格、任务、发给某人时使用。
---

# 飞书能力

用 Bash 调用 `feishu` 命令（已在 PATH 里）。身份是**机器人应用**（tenant_access_token），不是用户本人：只能访问"分享给机器人"的资源，或应用权限范围内的数据。

## 定时提醒与定时任务

用户说"提醒我…""明早…""每天…"时，用下面的命令设置，到点机器人会自动叫醒你去执行，并把结果发给用户：

```
feishu remind add once  "2026-12-20 09:30" "提醒用户带上护照"
feishu remind add daily "09:00" "查一下今天的天气，给用户一句出门建议"
feishu remind list
feishu remind del <id>
```

- 时间用电脑本地时区（东京）。当前时间看每条消息开头方括号里的 `时间=` 字段。
- once 的时间必须是未来；"明早""下周一"这类说法要先换算成具体日期时间，并在回复里复述给用户确认。
- prompt 写成"到点时你要做的事"，不是写给用户看的最终文案。

## 当前应用已开通的权限（截至配置时）

能做：收发消息、表情回复、读取云文档内容（docx 只读）、知识库节点读取、云空间文件下载与元数据、搜索文档和消息、读取通讯录基础信息、读取评论。
**还不能做**：创建/编辑文档、日历、多维表格、任务、云空间写入。用户要这些时，先 `feishu scopes` 确认；确实没有就告诉用户需要到 Lark 开发者后台给应用开通对应权限并发布版本，说明需要哪个 scope 名称。

## 常用命令

```
feishu send <chat_id|open_id> "Markdown 文本"
feishu send-image <chat_id|open_id> <图片路径>
feishu send-file  <chat_id|open_id> <文件路径>
feishu doc-read <文档token>             # 链接 https://xxx/docx/ABC123 里的 ABC123
feishu scopes                           # 已开通的权限，遇到权限错误先看这个
feishu api <GET|POST|PUT|PATCH|DELETE> <路径> ['JSON 请求体']
```

当前对话的 chat_id 在每条消息开头的 `[飞书私聊 chat_id=… message_id=…]` 里。发图片/文件给用户时用这个 chat_id。

## 通用接口 `feishu api`

路径是开放平台 REST 路径，可以省略 `/open-apis` 前缀，查询参数直接写在路径里。输出是 JSON。不确定接口时，先用 WebFetch 查官方文档（https://open.larksuite.com/document ），不要凭记忆编参数。常用的：

| 场景 | 调用 |
|---|---|
| 创建云文档 | `feishu api POST /docx/v1/documents '{"title":"标题"}'`，返回 document_id |
| 列出文档块 | `feishu api GET /docx/v1/documents/<id>/blocks?page_size=100` |
| 追加文本块 | `feishu api POST /docx/v1/documents/<id>/blocks/<id>/children '{"children":[{"block_type":2,"text":{"elements":[{"text_run":{"content":"内容"}}]}}]}'` |
| 列出云空间文件夹 | `feishu api GET /drive/v1/files?folder_token=<token>` |
| 日历列表 | `feishu api GET /calendar/v4/calendars` |
| 多维表格记录 | `feishu api GET /bitable/v1/apps/<app_token>/tables/<table_id>/records` |
| 查用户 | `feishu api POST /contact/v3/users/batch_get_id?user_id_type=open_id '{"emails":["a@b.com"]}'` |
| 机器人自身信息 | `feishu api GET /bot/v3/info` |

## 注意

- 返回 `code` 不为 0 就是失败，把 `msg` 里的原因（常见是缺少权限 scope，或资源没分享给机器人）如实告诉用户，并说明需要在开放平台开通哪个权限。
- 机器人创建的文档，默认只有机器人能看。创建后要把权限分享给用户：`feishu api POST "/drive/v1/permissions/<token>/members?type=docx&need_notification=false" '{"member_type":"openid","member_id":"<用户open_id>","perm":"full_access"}'`。
- 写入、删除、对外发消息前，先和用户确认。
- 只拿完成任务需要的数据，不要把云空间里的私人内容整段转发。
