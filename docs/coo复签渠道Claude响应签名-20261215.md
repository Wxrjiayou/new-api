# coo复签渠道的 Claude 回复与思考块签名

2026-12-15 · 非流式 Messages API · 14 个模型 ID · 渠道配置修改后

**最新一轮的 168 条回复各带一条签名，完整签名全部不同。** 合并配置修改后的上一轮，224 条签名仍然全部不同。两个各长 12 字节的字段也各有 224 个不同值。重复出现在其他字段，包括 UUID 和一组 64 字节值。

| 指标 | 最新一轮 P4–P6 | 修改后合计 P3–P6 |
|---|---:|---:|
| 请求数 / 解析成功的签名数 | 168 / 168 | 224 / 224 |
| 完整签名不同值数 | 168 | 224 |
| 带可见思考文字的回复 | 40 | 52 |
| 含 UUID 的签名 / UUID 不同值数 | 108 / 98 | 144 / 125 |
| 至少出现两次的 UUID 值数 | 7 | 15 |
| `f2.f2` 中 12 字节值 / `f2.f3` 的不同值数 | 168 / 168 | 224 / 224 |
| `f2.f4` / `f2.f5` 的不同值数 | 168 / 168 | 224 / 224 |

合计列包含最新一轮。每个重复值无论出现多少次都算一组。所有查重直接比较解码后的完整字节或指定字段的完整值。既往跨批次汇总包含修改前的样本，本报告只读取下文两批原始响应。

## 回复里能看到什么

本地保存的 JSON 外层记录请求时间 `utc`、HTTP 状态 `http`、请求参数 `params` 和响应体 `response`。以下是响应体的精简示意，省略了部分字段。

```json
{
  "type": "message",
  "role": "assistant",
  "model": "claude-sonnet-5",
  "id": "msg_…",
  "req_id": "req-…",
  "content": [
    {"type": "thinking", "thinking": "", "signature": "…"},
    {"type": "text", "text": "…"}
  ],
  "stop_reason": "end_turn"
}
```

- 追查渠道请求用 `response.req_id`，消息 ID 取自 `response.id`。最新一轮两类 ID 各有 168 个不同值。14 个请求模型 ID 均与各自响应的 `model` 相符。
- 167 条依次返回 `thinking` 和 `text`，以 `end_turn` 结束。[Fable 5-1 的 P6 追问](sig_coo_20261215_p456/claude-fable-5-1/P6/R2.json) 达到 `max_tokens`，只有带签名的思考块。合计列还计入上一轮 Haiku 5-5 的一次 `refusal`，该响应同样带有签名。
- 128 条回复的 `thinking` 文字为空，仍可从同一块的 `signature` 读取签名。统计时按块类型查找，避免因文字为空漏记。最新一轮 168 条都能严格 Base64 解码。
- 响应还包括 `usage`、`container`、`diagnostics`、`stop_details` 和 `stop_sequence`。其中 6 条另含 `context_management`。此处记录渠道实际返回的键，其他服务不一定采用相同字段。

## 最新一轮的 14 个模型

每个 ID 有 12 个样本。模型列链接到对应的 P4 首次响应字段树。字节数按 Base64 解码后的整条签名计算。表中“可见”指有非空思考文字的回复数，“UUID”列为该 ID 内不同值数 / 有该字段的样本数，“双 f2”指同一条签名中 `f2.f2` 出现两次的样本数。各模型的 UUID 可能重合。

| 请求模型 ID | 外层 f1 | f2.f1.f1 取值 | UUID | 可见 | 双 f2 | 字节数范围 | 中位数 |
|---|---:|---|---:|---:|---:|---:|---:|
| [claude-fable-5](sig_coo_20261215_p456/claude-fable-5/P4/R1.block0.tree.txt) | 2 | 15、16 | 9/12 | 0 | 2 | 554–1963 | 769.5 |
| [claude-fable-5-1](sig_coo_20261215_p456/claude-fable-5-1/P4/R1.block0.tree.txt) | 4 | 19、20 | 缺失 | 0 | 0 | 846–8797 | 1131.5 |
| [claude-fable-5-2](sig_coo_20261215_p456/claude-fable-5-2/P4/R1.block0.tree.txt) | 4 | 19、20 | 缺失 | 0 | 0 | 925–2638 | 1240 |
| [claude-haiku-4-5](sig_coo_20261215_p456/claude-haiku-4-5/P4/R1.block0.tree.txt) | 缺失 | 16 | 12/12 | 12 | 0 | 884–1565 | 994.5 |
| [claude-haiku-4-5-20251001](sig_coo_20261215_p456/claude-haiku-4-5-20251001/P4/R1.block0.tree.txt) | 缺失 | 16 | 12/12 | 12 | 0 | 905–1303 | 1057 |
| [claude-haiku-5-5](sig_coo_20261215_p456/claude-haiku-5-5/P4/R1.block0.tree.txt) | 4 | 18、19、20 | 缺失 | 0 | 0 | 908–3115 | 1109.5 |
| [claude-opus-4-6](sig_coo_20261215_p456/claude-opus-4-6/P4/R1.block0.tree.txt) | 缺失 | 15、16 | 9/12 | 4 | 0 | 612–2557 | 842.5 |
| [claude-opus-4-7](sig_coo_20261215_p456/claude-opus-4-7/P4/R1.block0.tree.txt) | 缺失 | 15、16 | 12/12 | 0 | 0 | 579–2379 | 732.5 |
| [claude-opus-4-8](sig_coo_20261215_p456/claude-opus-4-8/P4/R1.block0.tree.txt) | 缺失 | 15、16 | 12/12 | 0 | 0 | 555–2679 | 820 |
| [claude-opus-5](sig_coo_20261215_p456/claude-opus-5/P4/R1.block0.tree.txt) | 2 | 16 | 12/12 | 0 | 3 | 513–2499 | 797.5 |
| [claude-opus-5-5](sig_coo_20261215_p456/claude-opus-5-5/P4/R1.block0.tree.txt) | 4 | 19、20 | 缺失 | 0 | 0 | 925–2843 | 1254 |
| [claude-sonnet-4-6](sig_coo_20261215_p456/claude-sonnet-4-6/P4/R1.block0.tree.txt) | 缺失 | 15、16 | 11/12 | 12 | 6 | 775–2044 | 1255 |
| [claude-sonnet-5](sig_coo_20261215_p456/claude-sonnet-5/P4/R1.block0.tree.txt) | 缺失 | 15、16 | 12/12 | 0 | 5 | 522–2421 | 725 |
| [claude-sonnet-5-5](sig_coo_20261215_p456/claude-sonnet-5-5/P4/R1.block0.tree.txt) | 4 | 19、20 | 缺失 | 0 | 0 | 964–2867 | 1223.5 |

按外层 `f1`、内层 `f2.f1.f7` 和可读字段的组合，本轮观察到三种结构。这些分组只描述样本。

| 外层 f1 | f2.f1.f7 | 模型数 / 签名数 | f2.f1 内部可读信息 |
|---|---:|---:|---|
| 缺失 | 0 | 7 / 84 | 有模型名、UUID 和 64 字节字段 |
| 2 | 1 | 2 / 24 | Fable 5 和 Opus 5 均有上述三项 |
| 4 | 1 | 5 / 60 | 头部均长 16 字节，含 f1、f3、f7、f8，未见模型名、UUID 和 64 字节字段 |

**系列内部也有差异。** Fable 5 可以读出模型名和 UUID，Fable 5-1 与 5-2 的头部精简为 16 字节。Opus 5、Sonnet 5 都带 UUID，但外层 f1 不同。两个 Haiku 4.5 请求 ID 的签名都写有 `claude-haiku-4-5-20251001`。仅凭这个字符串无法推断实际路由。

## 签名的字段位置

下图按 Protobuf 线格式列出本轮出现过的字段。缩进表示嵌套层级，`f2.f1.f11` 表示先进入外层字段 2，再进入字段 1，最后读取字段 11。字段顺序可能变化。

```text
签名
├─ f1       整数，缺失、2 或 4
├─ f2       可按嵌套消息解析
│  ├─ f1    头部，16–160 字节
│  │  ├─ f1    整数，15 / 16 / 18 / 19 / 20
│  │  ├─ f3    整数，2
│  │  ├─ f5    64 字节，可选
│  │  ├─ f6    模型名，可选
│  │  ├─ f7    整数，0 或 1
│  │  ├─ f8    字符串 thinking
│  │  ├─ f11   UUID 字符串，36 字节，可选
│  │  ├─ f14   16 字节，可选
│  │  └─ f17   整数，1，可选
│  ├─ f2    额外的变长值，33–2175 字节，16 条中出现
│  ├─ f2    12 字节，每条一次
│  ├─ f3    12 字节，每条一次
│  ├─ f4    48 字节
│  └─ f5    68–8691 字节
├─ f3       整数，1
└─ f4       194–332 字节，3 条中出现
```

**同一编号需要结合层级和出现次数读取。** 外层 `f3` 是整数 1，头部 `f2.f1.f3` 是整数 2，`f2.f3` 才是 12 字节值。最新一轮中，152 条签名只有一个 `f2.f2`，另 16 条先出现额外变长值，再出现 12 字节值。统计时保留每一次出现，按长度取出 12 字节项。将同名字段覆盖或一律选择第一项都会丢失信息。

外层 `f4` 在 Opus 4-8、Opus 5、Sonnet 5 各出现一次。头部 `f14`、`f17` 在 Fable 5、Opus 5、Sonnet 4-6 分别出现 1、3、1 次。

## 重复值对应哪些请求

最新一轮 7 组 UUID 重复中，有 3 组跨请求模型 ID。两组关联两个 Haiku 4.5 ID，另一组同时出现在 Haiku 4.5 日期版与 Opus 5。下表每行代表一个不同的 UUID，以模型及题号定位样本。链接可查看原始请求 ID。所有组内的完整签名均不相同。

| 组 | 最新一轮命中的请求 |
|---:|---|
| 1 | [fable-5 P4/R1](sig_coo_20261215_p456/claude-fable-5/P4/R1.json)、[fable-5 P4/E1](sig_coo_20261215_p456/claude-fable-5/P4/E1.json)、[fable-5 P5/R3](sig_coo_20261215_p456/claude-fable-5/P5/R3.json)、[fable-5 P6/E1](sig_coo_20261215_p456/claude-fable-5/P6/E1.json) |
| 2 | [haiku-4-5 P5/R3](sig_coo_20261215_p456/claude-haiku-4-5/P5/R3.json)、[haiku-4-5-20251001 P5/R3](sig_coo_20261215_p456/claude-haiku-4-5-20251001/P5/R3.json) |
| 3 | [haiku-4-5 P6/E1](sig_coo_20261215_p456/claude-haiku-4-5/P6/E1.json)、[haiku-4-5-20251001 P4/R3](sig_coo_20261215_p456/claude-haiku-4-5-20251001/P4/R3.json) |
| 4 | [haiku-4-5-20251001 P6/R1](sig_coo_20261215_p456/claude-haiku-4-5-20251001/P6/R1.json)、[opus-5 P4/R3](sig_coo_20261215_p456/claude-opus-5/P4/R3.json) |
| 5 | [opus-4-6 P4/R1](sig_coo_20261215_p456/claude-opus-4-6/P4/R1.json)、[opus-4-6 P5/E1](sig_coo_20261215_p456/claude-opus-4-6/P5/E1.json)、[opus-4-6 P6/E1](sig_coo_20261215_p456/claude-opus-4-6/P6/E1.json) |
| 6 | [opus-4-6 P4/R2](sig_coo_20261215_p456/claude-opus-4-6/P4/R2.json)、[opus-4-6 P5/R1](sig_coo_20261215_p456/claude-opus-4-6/P5/R1.json) |
| 7 | [sonnet-4-6 P4/E1](sig_coo_20261215_p456/claude-sonnet-4-6/P4/E1.json)、[sonnet-4-6 P5/E1](sig_coo_20261215_p456/claude-sonnet-4-6/P5/E1.json) |

修改后的两轮共有 7 个 UUID 值跨轮出现。下列两条响应还使用了相同的 `f2.f1.f5`，即头部的 64 字节字段。两轮共有 144 条签名带该字段，得到 143 个不同值。

- [sonnet-5 P3/E1](sig_coo_20261215_updated/claude-sonnet-5/P3/E1.json) · `req-1797342943978243740` · 967 字节
- [sonnet-5 P6/R1](sig_coo_20261215_p456/claude-sonnet-5/P6/R1.json) · `req-1797343353473566370` · 967 字节

这两条 Sonnet 5 签名都长 967 字节，整个头部 `f2.f1`（含 UUID）相同。逐字节比较发现 253 个位置不同。两个 12 字节值、`f2.f4` 和 `f2.f5` 均不同。字段重复只说明对应位置的字节相同。官方未确认 `f2.f1.f11`、`f2.f2` 或 `f2.f3` 的密码学用途，因此不能据此认定 nonce 复用，也不能由字节不同证明每次均为独立签发。

## 数据来源与复核方法

| 批次 | 题目 | 每个模型请求数 | 原始数据 |
|---|---|---:|---|
| 修改后上一轮 | P3 格点路径 | 4 | [题目与模型列表](sig_coo_20261215_updated/manifest.json) · [本批汇总](sig_coo_20261215_updated/summary.json) |
| 最新一轮 | P4 年龄、P5 鸡兔同笼、P6 扑克牌概率 | 12 | [题目与模型列表](sig_coo_20261215_p456/manifest.json) · [本批汇总](sig_coo_20261215_p456/summary.json) |

每题 R1 首次提问，R2 带回 R1 的完整回答并修改条件追问，R3 和 E1 各用新对话重发原题。最新一轮在三道题的 R1–R3 全部结束后才发 E1。两个 Haiku 4.5 ID 使用 `enabled`，思考预算 1024、输出上限 1536。其他 ID 使用 `adaptive`，输出上限 768。思考模式不同也可能影响可见文字及长度分布。

原始数据按“批次 / 模型 / 题号 / 轮次”保存。对每个 `thinking.signature` 严格解码，与同名 `.bin` 核对后，按字段号和长度读取外层、`f2` 与 `f2.f1`。二进制字段不再递归猜测内部类型，UUID 仅统计路径 `f2.f1.f11`。附件的 `.tree.txt` 使用通用启发式解析，随机字节偶尔也能被解释为子消息，复查请以原始字节为准。

[Anthropic Python SDK](https://github.com/anthropics/anthropic-sdk-python/blob/main/src/anthropic/types/thinking_block.py) 将签名定义为不透明字符串，要求回传时原样保留。[流式文档](https://platform.claude.com/docs/en/build-with-claude/streaming) 说明签名通过 `signature_delta` 传递。本轮只测非流式响应。[Protobuf 编码规范](https://protobuf.dev/programming-guides/encoding/) 说明字段编号和线类型如何编码。本文字段树来自样本观察，未取得官方内部消息定义，也未对签名做密码学验真。
