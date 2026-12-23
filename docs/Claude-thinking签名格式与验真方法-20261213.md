# Claude thinking 签名：格式、流式差异、三个样本解析与验真方法

> 证据等级：**[官]** Anthropic/AWS 公开文档（本次只读到搜索摘要，未通读原文）；**[社]** 社区文章；**[测]** 我们对三个样本的本地解析；**[推]** 推断，无文档支持。
> 没有标等级的句子默认是 [测]。签名格式 Anthropic 没有公开，所有结构结论只对这三个样本成立。

## 1. 结论先行

1. 签名是 Anthropic 服务端的加密信封，客户端解不出思维链，也不能离线验证真伪。
2. 能离线做的是：解出明文头部（模型、nonce），检查一致性，查重放。
3. 能定性的只有一种办法：把块原样回传给上游，再改一个字符回传，看服务端是否拒绝。
4. 客户说的"同一签名出现在多个响应"，对应的是 nonce 重复检测，逻辑成立，但要先拿到全长签名排除截断哈希。
5. 三个样本里没有出现重放，但样本 C 的头部结构与 A、B 差异很大，来源需要确认。

## 2. 签名是什么（公开信息）

- thinking 块的完整思维链被加密后放在 `signature` 字段里 [官]。
- 回传给 API 时，签名用来校验这个块确实由 Claude 生成 [官]。
- Claude 4 及之后，签名比旧模型长得多 [官]。样本长度 4648–9280 字符，社区文章里"500–2000 字符"的说法已过时 [社]。
- `display` 为 `omitted` 时，`thinking` 字段是空串，推理内容仍在签名里，照常计费 [官]。
- 回传必须原样：篡改块内容或签名会被拒 [官]。
- 新一代模型的 preserved thinking：块绑定到产生它的对话，换对话回传报 400，文案为 ``Invalid `signature` in `thinking` block. The block is bound to a different conversation``。篡改或无法解密的签名是另一种 400，同样的开头但**没有** "bound to a different conversation" 这句 [官，来自 Anthropic 的 claude-api 迁移指南]。这个区分可以用来判断问题类型。
- Bedrock 也有 thinking 加密机制（AWS 文档页 "Thinking encryption"）[官，仅标题和摘要]。

## 3. 流式与非流式

**非流式**：响应 `content` 数组里是完整的块：

```json
{"type":"thinking","thinking":"","signature":"E...base64..."}
```

**流式（SSE）**：块被拆成事件 [官]：

```
content_block_start   {type:"thinking", thinking:""}
content_block_delta   {type:"thinking_delta",  thinking:"..."}   // 可有多个；omitted 时可能没有文本
content_block_delta   {type:"signature_delta", signature:"E..."}  // 只有一个，在 stop 之前
content_block_stop
```

要点：

| 点 | 说明 | 等级 |
|---|---|---|
| 签名一次性到达 | `signature_delta` 只发一次，不是逐段增量 | [官] |
| 位置 | 在该块的 `content_block_stop` 之前 | [官] |
| 自制聚合易丢签名 | 只拼 `thinking_delta`、漏 `signature_delta`，得到空签名，下一轮回传会 400；官方建议用 SDK 的 final message 组装 | [官] |
| 空 thinking 的块也要保留 | 序列化时跳过 `thinking` 为空的块，会把仅含签名的块丢掉 | [官] |
| 流式与非流式的签名是否同构 | 同一请求两种模式各发一次，签名不同（nonce 不同）是正常的。字节格式是否一致，**我们没有流式样本，未验证** | [推] |

**协议转换的风险**：把 Claude 响应转成 OpenAI 格式（`reasoning_content`）时，签名没有对应字段，容易被丢弃或重写。社区总结的"回传返回 400"多数出在这里 [社]。

## 4. 三个样本解析

脚本：[claude_sig_parse.py](claude_sig_parse.py)。三个样本的 `model` 都是 `claude-opus-4-7`。

### 4.1 共同的外层结构

```
protobuf
├─ field 2（主消息，长度 3479 / 4031 / 6955）
│   ├─ field 1  头部（明文，约 137–196 字节）
│   ├─ field 2  12 字节
│   ├─ field 3  12 字节
│   ├─ field 4  48 字节
│   └─ field 5  密文主体（3199 / 3759 / 6734 字节）
└─ field 3  整数 1
```

- base64 解码后的第一个字节都是 `0x12`（字段 2、长度分隔），所以三条签名都以 `E` 开头。
- 解析到最后一个字节恰好结束，没有残留。
- field 2/3/4 的用途无文档。12 字节像 nonce、48 字节像密钥封装或认证标签，**仅是形态推测** [推]。

### 4.2 头部字段对照

| 字段 | 含义（观察） | A | B | C |
|---|---|---|---|---|
| 1 | 整数 | 20 | 20 | **16** |
| 3 | 整数 | 2 | 2 | 2 |
| 5 | 64 字节随机块 | 有 | 有 | 有 |
| 6 | 绑定模型名 | claude-opus-4-7 | 同 | 同 |
| 7 | 整数 | 0 | 0 | 0 |
| 8 | 块类型 | thinking | thinking | thinking |
| 11 | nonce（UUIDv4，36 字符） | 有 | 有 | 有 |
| 14 | 16 字节二进制 | 无 | **有** | 无 |
| 15 | `uprof_` 开头的字符串（30 字符） | **有** | 无 | 无 |
| 17 | 整数 1 | 无 | **有** | 无 |
| 19 | 嵌套消息，内含模型名 | 有 | 有 | **无** |
| 21 | Unix 秒，疑似签发时间 | 有 | 有 | **无** |
| 22 | 整数 2 | 无 | **有** | 无 |

### 4.3 三个样本的具体值

| | A | B | C |
|---|---|---|---|
| 响应 id | `msg_01h0095N92EQJYSopw5KGTYi` | 未提供 | 未提供 |
| base64 长度 / 解码字节 | 4648 / 3484 | 5384 / 4036 | 9280 / 6960 |
| sha256 | `35bc56c1…ba20e` | `9cec3028…17262` | `e4cf05cd…9e303` |
| nonce | `3b93a5dd-7302-483f-aeae-362075548ae1` | `02812373-138d-4a58-874b-33e46fa50871` | `5a18f986-e8f7-46df-ba76-9b088f292e70` |
| field 21 换算 | 2026-12-13 10:10:39 UTC | 2026-12-12 08:06:01 UTC | 无 |
| 密文（field 5） | 3199 字节 | 3759 字节 | 6734 字节 |
| 头部在外层的位置 | 最前 | 最前 | **最后**（字段顺序 4,2,5,3,1） |

### 4.4 几点说明

- **`uprof_` 不是 ULID**。我之前说它是 ULID 风格，不对：`011ChoYVGUJJ5AbHBMb6poZF` 含小写字母、只有 24 位，和 `msg_01h0095N…` 同属 Anthropic 的"前缀 + 01 + base58"风格。它的含义未知，叫"账号指纹"只是猜测 [推]。
- **field 21 当作签发时间**是推断 [推]。A 的该值比响应里 `req_id`（`req-1797156618…`，前 10 位解释成 Unix 秒为 10:10:18）晚 21 秒，生成 1746 个 thinking token 需要的时间与此相符。但 `req_id` 来自谁、含义是什么未确认，这只是一致，不是证明。
- **密文长度与 thinking token 的比例**：只有 A 有 token 数（1746），3199 ÷ 1746 ≈ 1.83 字节/token。一个样本，不能当判据。
- **A、B、C 头部不同**：同一个模型名下出现了三种头部布局。可能是不同账号类型、不同签发路径或不同版本，没有文档能区分。**C 缺少时间戳和 `uprof_`，需要确认它来自哪个渠道**。
- 解析器必须按字段号容错取值，不能用固定偏移。

## 5. 如何验真，如何判断复签

### 5.1 先定义问题

| 情形 | 含义 | 离线可查 | 需上游验证 |
|---|---|---|---|
| 重放 | 同一份真签名被复制到多个响应 | nonce / 全长哈希重复 | — |
| 篡改 | 改了块内容或签名，原件是真的 | 与响应体模型不符、长度与 token 不符 | 是 |
| 伪造 | 非 Claude 的模型，中转自己生成签名串 | 结构异常、熵低、nonce 不是 v4 | 是（最强） |
| 正常 | 上游原样返回 | 全部一致 | 回传通过 |

### 5.2 第一层：离线检查（成本几乎为零）

对每个响应的每个 thinking 块：

1. base64 能解码，protobuf 解析刚好走到末尾。
2. 头部有模型名，且等于响应体 `model`。
3. 头部有 `thinking` 标签。
4. nonce 是 UUIDv4。
5. **nonce 全局唯一**：同一 nonce 出现在不同 `msg_id` 下报警。同一 `msg_id` 出现多次是正常的（重试、缓存回放、流式与聚合）。
6. 全长 sha256 去重，不要用截断哈希。
7. 密文熵 ≥ 7.9 bits/byte；密文长度与 `thinking_tokens` 同量级。
8. 同一渠道的头部布局保持稳定，混入多种布局要查原因。

局限：原样复制一条真签名，1–4、7 全过，只会在第 5、6 项暴露。用随机字节填充但保留头部的伪造，只有第 7 项和第二层能抓到。

### 5.3 第二层：回传验证（定性）

原理：只有真上游会校验签名 [社，官]。社区测试方法：回传完整签名返回 200，把签名末尾 8 个字符改掉返回 400 `Invalid signature`；两次都 400 说明中转破坏了 thinking 块（常见于转成 OpenAI 格式）[社]。

操作：

1. 对被测渠道发一个会触发 thinking 的请求，保存完整响应块。
2. 第二轮：同渠道、同模型，把块**逐字节原样**放进 assistant 消息，附上完整原始历史。
3. 对照：改动签名中间的一个字符再发一次。

建议改**中间**而不是末尾。三个样本的末尾是 protobuf 的收尾字段，改末尾 8 个字符可能因为解析失败而 400，和"解密失败"混在一起。

判读：

| 原样回传 | 改一字符 | 含义 |
|---|---|---|
| 通过 | 400 | 签名是真的，且有校验 |
| 通过 | 通过 | 上游不校验；或模型不读这个块被静默丢弃，需要排除 |
| 400 | 400 | 块在途中被破坏（协议转换/重写），或签名是假的，先排除自家网关改动 |
| 400 | 通过 | 异常，重测 |

注意：

- 必须同模型。换模型回传块会被静默丢弃，请求"成功"但什么都没验证 [官]。
- 区分 400 的文案：含 "bound to a different conversation" 是真签名但对话不匹配；不含是被篡改或无法解密 [官]。
- 回传测试需要 thinking 的最小预算和少量 token，有成本。

### 5.4 判定"复签"

按证据强弱：

1. **强**：nonce 或全长哈希在不同 `msg_id` 下重复，且排除了重试/缓存。
2. **强**：原样回传 400（排除自家改动后），或改一字符仍然通过。
3. **中**：签名里的模型与响应体 `model` 不一致；时间戳与请求时间对不上；头部布局在同一渠道里混杂。
4. **弱**：长度、熵的异常，只能作为线索。

客户的截图（`53fa2307649e`，11 个响应，含 `msg_01…` 与 `msg_bdrk_…`）属于第 1 类。落地前要拿到他们的完整签名和哈希算法，确认不是前缀哈希。

### 5.5 排除误报

- 网关重试或缓存把同一份响应体投给多个请求。
- 客户把请求里回传的历史 thinking 块也算进"响应"。
- 客户工具只比较签名前 N 字符：三个样本头部都是以 `Er…`/`Ep…`/`Eq…` 起头的相似结构，前缀确实容易撞。
- 聚合代码漏掉 `signature_delta`，导致空签名被统一记成同一个值。

## 6. 局限与未知

- 官方没有公开签名格式，这份结构是三个样本的观察，不是规范。
- 没有流式样本；没有 Bedrock/Vertex 渠道的签名样本，不要假定它们和直连同构。
- 样本数少，别用任何数值比例当判据。
- 其他模型（Sonnet、Fable 等）头部可能不同；Anthropic 随时可能调整。
- 解析不出来要输出"无法判断"，不要当成"伪造"。

## 7. 来源

- Anthropic 流式文档（signature_delta 位置）：https://platform.claude.com/docs/en/build-with-claude/streaming
- Anthropic thinking 文档（签名用途、加密）：https://platform.claude.com/docs/en/build-with-claude/thinking
- AWS Bedrock thinking encryption：https://docs.aws.amazon.com/bedrock/latest/userguide/claude-messages-thinking-encryption.html
- 社区，中转验真与签名篡改测试：https://dev.to/mupromax/how-to-check-whether-your-claude-api-relay-is-serving-the-real-model-what-works-what-doesnt-ke1
- 社区，`Invalid signature in thinking block` 成因：https://kunavo.com/guides/claude-invalid-signature-thinking-block
- 社区，LiteLLM 对仅签名 thinking 块的处理：https://github.com/BerriAI/litellm/pull/38809
- 以上网页均只读到搜索摘要，未能通读原文。"bound to a different conversation"和两种 400 的区分来自 Anthropic 官方 claude-api 迁移指南的本地副本。
