# Claude thinking 签名渠道测试报告

> 测试日期：2026-12-14
> 工具：[claude_sig_probe.py](claude_sig_probe.py)（三次请求采集）、[claude_sig_parse.py](claude_sig_parse.py)（离线解析）
> 原始响应：`sig_out/`（sonnet-4-6）、`sig_adaptive/`、`sig_hard/`（sonnet-5-5）

## 1. 测试条件

两个渠道指向同一端点 `https://us.ccooapi.top`，使用不同 key：

| 渠道名 | 可用模型（`/v1/models`） |
|---|---|
| coo复签 | 14 个，含 claude-sonnet-4-6、claude-sonnet-5-5 |
| coo现签 | 6 个：fable-5 / fable-5-1 / fable-5-2 / haiku-5-5 / opus-5-5 / **sonnet-5-5** |

现签 key **没有** sonnet-4-6，所以第一轮测试它返回 503「所请求的模型当前不可用」。为做同模型对比，两个渠道统一改用 `claude-sonnet-5-5`。

### 三次请求的设计

| 请求 | 内容 | 判断用途 |
|---|---|---|
| R1 | 新对话 A 第 1 轮 | 基准 |
| R2 | 对话 A 第 2 轮，原样回传 R1 的 assistant content | 与 R1 共享对话 |
| R3 | 新对话 B，与 R1 相同 prompt | 同提示、不同对话 |

判定规则：三次相同 = 固定；R1=R2≠R3 = 会话绑定；三次不同 = 每次不同。

## 2. 实测数据

### 2.1 coo复签 / claude-sonnet-4-6 / thinking `enabled` budget 1024

| | R1 | R2 | R3 |
|---|---|---|---|
| msg_id | msg_01Qp7xKG95xQyau6PU2p5atL | msg_01hZ7F4PVJF9pGcr9ic0NMxj | msg_01Q5oKHuoX0tytDnsepS5CfF |
| 签名 b64 / raw | 2500 / 1875 B | 1004 / 752 B | 3328 / 2494 B |
| sha256 前缀 | 143f3076cd7e82cf | d0c1f8b68691c07c | bb473b787865acfe |
| 熵 | 7.901 | **7.694** | 7.916 |
| nonce | 5c674942-0552-4b4d-a74e-1dedb9f6ec4b | 372ae808-faca-4157-b9c7-65c647f746cf | 31d0a319-90ff-4d44-8ff7-104dcc1f7df4 |

结构（R1）：

```
field 2  msg(1870)
  field 1  msg(139)           <- 明文头
    field  1  varint 15
    field  3  varint 2
    field  5  bytes(64)
    field  6  string claude-sonnet-4-6
    field  7  varint 0
    field  8  string thinking
    field 11  string 5c674942-…-1dedb9f6ec4b   <- UUID nonce
  field 2  bytes(12)
  field 3  bytes(12)
  field 4  bytes(48)
  field 5  bytes(1647)        <- 密文主体
field 3  varint 1
```

R2、R3 在 `field 2` 中**多出一个大字段**（R2 为 389 B、R3 为 2138 B），此时 `field 5` 缩小到 132 / 126 B。R1 没有这个额外字段。也就是说这个渠道的签名在 `field 2` 上是**重复字段**，长度随内容变化。

### 2.2 coo复签 / claude-sonnet-5-5 / thinking `adaptive`

| | R1 | R2 | R3 |
|---|---|---|---|
| thinking_tokens | 842 | （未记录） | 686 |
| 签名 raw | 3172 B | 4469 B | 2625 B |
| sha256 前缀 | aff9de94a128b603 | d4e08fff87029b71 | 52b06be74f25cde0 |
| 熵 | 7.936 | 7.960 | 7.940 |
| nonce | 无 | 无 | 无 |

强推理 prompt 再跑一次：

| | R1 | R2 | R3 |
|---|---|---|---|
| thinking_tokens | 404 | 3002 | 469 |
| 签名 raw | 1914 B | 17506 B | 1930 B |
| sha256 前缀 | ed400429f8c26d53 | 9f54d1d109bf9d1c | 6c24f35d79107f60 |
| 熵 | 7.911 | 7.989 | 7.904 |

结构（sonnet-5-5）：

```
field 1  varint 4             <- 外层新增，4-6 没有
field 2  msg(...)
  field 1  msg(139)           <- 明文头
    field  1  varint 19~20
    field  3  varint 2
    field  7  varint 1
    field  8  string thinking
  field 2  bytes(12)
  field 3  bytes(12)
  field 4  bytes(48)
  field 5  bytes(密文)
field 3  varint 1
```

### 2.3 coo现签 / claude-sonnet-5-5 / thinking `adaptive`

三次全部 HTTP 200，但 **`content` 里没有任何 thinking 块**：

| prompt | R1 thinking_tokens | R3 thinking_tokens | 块类型 |
|---|---|---|---|
| AEAD 100 字 | 0 | 0 | `['text']` |
| 17^23 mod 1000 | 0 | 0 | `['text']` |

## 3. 结构对比：sonnet-4-6 vs sonnet-5-5

| 位置 | 4-6 | 5-5 |
|---|---|---|
| 外层 field 1 | 无 | varint 4（固定） |
| 头 field 1 | 15 / 16 / 16 | 19 / 19 / 20 与 20 / 19 / 19 |
| 头 field 3 | 2 | 2（固定） |
| 头 field 5（64 字节随机块） | 有 | **无** |
| 头 field 6（绑定模型名） | 有 | **无** |
| 头 field 7 | 0 | **1**（固定） |
| 头 field 8 | `thinking` | `thinking`（固定） |
| 头 field 11（UUID nonce） | 有 | **无** |
| 头 field 19 / 21 | 无 | 无 |
| 头 field 14 / 17 / 22 | 无 | 无 |
| 外层 field 2 / 3 / 4 / 5 | 12 / 12 / 48 / 密文 | 12 / 12 / 48 / 密文（相同） |

结论：**sonnet-5-5 的明文头被大幅削减**。之前讨论的"改 nonce、改模型名"在这代模型上已经没有对象——头部只剩两个常量（3=2、7=1）、块类型标签和一个小整数（field 1，19–20 波动）。

## 4. 固定 / 变化的字段

### coo复签 / sonnet-4-6

- 固定：`f2>f1>f3=2`、`f2>f1>f6=claude-sonnet-4-6`、`f2>f1>f7=0`、`f2>f1>f8=thinking`、`f3=1`
- 每次不同：`f2>f1>f1`(15/16/16)、`f2>f1>f11`(nonce)、`f2>f1>f5`(64B)、`f2>f2`、`f2>f3`、`f2>f4`、`f2>f5`
- 结构不定：`f2>f2` 的数量（R1 一个，R2/R3 两个）

### coo复签 / sonnet-5-5

- 固定：`f1=4`、`f2>f1>f3=2`、`f2>f1>f7=1`、`f2>f1>f8=thinking`、`f3=1`
- 每次不同：`f2>f1>f1`(19/20)、`f2>f2`、`f2>f3`、`f2>f4`、`f2>f5`

## 5. 重复检测

把三个目录下全部 9 条签名做全长 sha256 与 nonce 比对：

```
签名总数: 9   唯一 sha256: 9   唯一 nonce: 3
重复 sha256: 无
重复 nonce: 无
```

**这 9 条里没有发现复签/重放。** 需要注意这只是 9 条样本、两次会话，不能证明该渠道从不复签，只能说明这次没抓到。

## 6. 判读

### 6.1 现签渠道为什么没有签名

同端点、同模型、同 prompt，复签返回 404–3002 个 thinking token，现签是 0。这不是"签名被剥掉"——如果上游思考过再被剥，`usage.output_tokens_details.thinking_tokens` 仍会大于 0。现签是**上游本身没有产生思考**。

两种可能，目前无法区分：

1. 该 key 被路由到不做 thinking 的后端（或非 Anthropic 后端）。
2. 该 key 的上游把 `adaptive` 当成关闭处理。

要区分，需要换一种强制思考的方式：`thinking.type = between_tools`，或换一个仍支持 `enabled` 的模型。现签 key 只有 5 系列模型，而 5 系列拒绝 `enabled`，所以只能试 `between_tools`。

### 6.2 R2 回传的结果

复签渠道的 R2 把 R1 的 thinking 块原样带回，返回 200 并给出了新的 thinking 块。说明至少这条路径接受自己的签名回传。

但 **200 不等于验真**：上游可能直接忽略回传的块而不校验。要定性必须做篡改对照（改中间一个字符再回传，应得 400）。

### 6.3 sonnet-5-5 的结构变化对"新样式开关"的含义

原以为可改写的对象是头部里的 nonce 和模型名。5-5 上这两个字段都不存在了，明文头里没有可承载标识的字段。剩下的可改写面只有：

- 外层 12/12/48 字节的密码学参数（改了就解不开）
- 密文主体（改了就解不开）
- 整个 base64 串的包装层（加前缀、换编码、换 JSON 字段名）

也就是说，**5-5 上"改签名内部字段"这条路基本关闭**，只能做外层包装。

## 7. 局限

- 每个渠道只跑了 3 次，样本不足以支撑"复签"或"不复签"的结论。
- `adaptive` 模式由模型自行决定是否思考，复签在简单 prompt 下也只用了 842 token，跨渠道比较受此影响。
- 熵值：sonnet-4-6 的 R2 为 7.694，低于文档里 7.9 的参考线。这是短样本的自然结果（752 B），不作为判据。
- 未做篡改回传测试，因此**没有任何一条签名被证明为真或为假**。
- 未测试流式路径（`signature_delta`）。
- 未测试 Bedrock / Vertex 渠道。
- `pb_walk` 对二进制字段只比较前 12 字节，判"相同"有极低概率的碰撞风险。

## 8. 建议的下一步

1. 对现签渠道用 `--thinking-type between_tools` 重跑一次，确认它是否完全不思考。
2. 对复签渠道做篡改对照：改签名中部一个字符再回传，看是否 400。
3. 扩大样本：同一渠道连跑 10 次以上，再做 sha256 / nonce 去重，才有资格判断"复签"。
