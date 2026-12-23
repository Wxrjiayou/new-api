# Claude thinking 签名 Bedrock 形态对齐 — 设计文档

> 2026-12-17 · 分支 `feat/dev-awsb` · 基线 `3d873f8c6`（含「保留 Claude 思考签名」开关）

## 与已有开关的关系

`feat/dev-awsb` 已落地独立开关 `preserve_claude_signature`：归一化路径上**跳过签名裁剪**，签名原样透传，无 Redis、无改写。本功能新增第二个独立开关 `awsb_claude_signature`，在其之上引入**存储与转换**：响应侧把签名明文头部对齐为 Bedrock 形态并把原始签名存入 Redis，请求回传时还原。两个开关互斥（见下文校验）：

| 开关 | 行为 |
|---|---|
| `preserve_claude_signature` | 纯透传：跳过归一化的签名裁剪，不改写字节，不依赖 Redis |
| `awsb_claude_signature`（本功能） | 转换 + 存储：响应侧重建签名明文头部，Redis 保存原文，回程还原 |

`feat/claude-sig-id-scramble`（UUID nonce 随机化）不在本分支范围：其 UUID 定位逻辑与本功能的 12 位数字 f11 形态冲突，本分支自包含实现存储与转换，不合并该分支代码。

## 目的

网关已有一条完整的 Bedrock 归一化链路（`ForceBedrockFormat` / `bedrockOverlay*`）：message id 切换为 `msg_bdrk_` 新一代格式、tool id 前缀对齐、错误壳对齐 `aws_invoke_error`、响应头白名单、usage 字段形状对齐。下游收到的响应体在 ID、错误、头部各层都是 Bedrock 形态。

thinking 块的 `signature` 是这条链路上最后一个仍保留上游原始形态的字段——同一个响应里，ID 和错误壳是一种来源的形状，签名是另一种来源的形状，下游按字段形态观察时能看出不一致。

Anthropic 官方把 signature 定义为不透明值，它的密码学校验只发生在上游；下游的观察面是 base64 解码后的明文 protobuf 头部。本功能把签名明文头部对齐为 Bedrock 侧观察到的形态（字段存在性、取值形状、字段顺序），使整条响应的形态一致；请求回传时通过 Redis 映射把签名还原为原始值再送上游，多轮 thinking 校验完全不受影响。

## 目标 / 非目标 / 反目标

**目标**

- 输出侧签名的明文头部与 AWSB 观察样本逐字段对齐（方案 B，全头重建）。
- 回程还原逐字节无损：上游收到的签名与它当初发出的完全一致。
- 渠道级独立开关 `awsb_claude_signature`，默认关闭；与 `preserve_claude_signature` 互斥（保存渠道时校验）。
- 失败不劣化：解析失败、Redis 不可用、写失败、模型无映射时一律原样透传原始签名。

**非目标**

- 不碰密文域：`f2.f2` / `f2.f3` / `f2.f4` / `f2.f5` 原样保留（下游无密钥，无法校验 AEAD；上游收到的是原签名）。
- 不处理 `redacted_thinking.data`（沿用透传开关的边界）。
- 不处理 5.5 系模型（haiku-5-5 / opus-5-5 / sonnet-5-5 / fable 系）：其 18 字节裸头与 Bedrock 侧本就相同，无需对齐。
- 不改请求侧、不改计费、不做三库验证（纯 Redis 存储，无 schema 变更）。

**反目标（做了就算失败）**

- 上游收到任何非原始签名 → 多轮 thinking 被上游 400。
- 为对齐引入每次变化的取值 → 同一渠道冒出多种字段值，制造新指纹。所有伪造值必须按固定策略生成。

## 约束

- `relaykit/` 独立模块改动需 `GOWORK=off go build ./...` 验证。
- 根模块 JSON 操作走 `common.Marshal` / `common.Unmarshal`，不直接用 `encoding/json`。
- 新 Go 代码遵循 AGENTS.md 现代 Go 规范（`any`、`for i := range n`、`strings.Cut` 等）。
- 测试用 `testify/require` + `testify/assert`，扩展 `claude_normalize_test.go`，不新建测试文件。
- Redis 运维约定：独立实例或独立 DB 序号，`maxmemory-policy` 不得为 `allkeys-lru`（键被静默回收会使对应会话回传时 miss，miss 虽不报错但会退化成透传）。

## 方案对比（已选定 B）

| | 方案 A：最小改写 | 方案 B：全头重建（选定） | 方案 C：整条颁发（最终实施） |
|---|---|---|---|
| 做法 | 只换 `f11`（UUID→12 位数字）和 `f6`（模型名映射） | 按模型档位重建整个明文头部 `f2.f1` | 整条签名重新生成：新头部 + 随机密文域 |
| 密文域 | 原样保留 | 原样保留 | 随机填充，长度保留 |
| 解析面 | f11 定位 | 头部 f6 + 四段保留字节 | 头部 f6 + f5 长度 |
| 通过检测 | 字段存在性即穿帮 | 「跨模型对照」表整体通过 | 同 B，且整条字节均由本网关颁发，无混合来源 |

选 B 的理由：对齐的目的就是让下游观察不出形态差异，A 在第一层检测就漏。实施阶段在 B 的基础上进一步选择方案 C（整条颁发）：上游永远看不到颁发版（回程整串还原），下游无密钥验不了密文域，整条新生成使签名不存在"头部一种来源、密文域另一种来源"的混合状态，且解析面反而更小（只需 f6 与 f5 长度），实现与测试更简单。头部 f5（64B）按模型取样本常量（实测 B/C 档两轮稳定；A 档两轮有差异但样本量不足以判定，统一按模型常量处理，跨请求稳定不制造新指纹）。

## 详细设计

### 1. 开关与互斥

`relaykit/dto/channel_settings.go` 新增（与已落地的 `PreserveClaudeSignature` 并列）：

```go
// AWSBClaudeSignature aligns the observable plaintext header of thinking
// signatures with the Bedrock-side shape on the response path, restoring the
// original signature on the request path via Redis. It requires Redis and
// cannot be combined with PreserveClaudeSignature.
AWSBClaudeSignature bool `json:"awsb_claude_signature,omitempty"`
```

`model/channel.go` 的 `ValidateSettings()` 增加互斥校验：两个开关同时为真时报错。理由：两者对签名路径的语义直接冲突——`preserve` 要求字节原样透传，本功能要求改写后下发，同一渠道同时开启无法给出一致行为。

### 2. 引擎：新文件 `relay/channel/claude/claude_sig_awsb.go`

**解析器**（不复用 scramble 的字节扫描法——整条颁发要重新序列化）：

```
base64 → 原始字节 → 按线格式解析
顶层: [f1 varint(可选，缺失与 0 分开)] f2 msg / f3 varint
f2 内: f1 msg(头部) / f2 12B / f3 12B / f4 48B / f5 密文
头部内: f6 (模型名文本)
只提取两样: 头部 f6（查表键）与 f2.f5 的长度（保持尺寸分布）
任意一层解析失败 → 整条签名原样透传
```

**档位模板**（字段存在性对齐 `awsb-claude-response-signatures.md` 跨模型对照表）：

| 档 | 模型 | 头部字段 | 处理 |
|---|---|---|---|
| A | haiku-4-5（两 ID）、opus-4-6、sonnet-4-6 | f1=20, f2=1, f3=2, f5(64B 常量), f6, f7=0, f8, f11, f14(16B), f17=1, f21, f22=2 | 整条颁发 |
| B | opus-4-7、opus-4-8 | f1=20, f2=1, f3=2, f5, f6, f7=0, f8, f11, f15(uprof_), f21（无 f14/f17/f22） | 整条颁发 |
| C | opus-5（外层 f1=2）、sonnet-5 | B 档 + f24(58B) + f27(96B) | 整条颁发 |
| D | haiku-5-5、opus-5-5、sonnet-5-5、fable 系 | 18 字节裸头，无 f6 | 整体透传不处理 |

**字段取值策略**：

| 字段 | 来源 |
|---|---|
| `f2.f1.f5`（64B） | 模型常量（每模型一条实测稳定值） |
| `f2.f2` / `f2.f3` / `f2.f4` | 随机填充（12/12/48B） |
| `f2.f5`（密文主体） | 随机填充，长度与原签名一致 |
| `f2.f1.f11` | 每次随机生成 12 位数字文本（保留 string 类型，允许前导零） |
| `f2.f1.f6` | 静态映射：opus-4-8→`claude-quince`、opus-5→`claude-honey`、sonnet-5→`claude-saffron`，其余直通 |
| `f2.f1.f14`（16B） | 模型常量（样本内同模型两轮同值、跨模型各异） |
| `f2.f1.f15` | 固定常量（样本 8 条全部同值） |
| `f2.f1.f17` / `f22` / 外层 `f3` / f24 / f27 全部字节 | 样本常量，内嵌字节模板 |
| `f2.f1.f21` | 当前 Unix 秒（实测语义即时间） |
| 外层 `f1` | 按模型：A/B 档缺失，opus-5=2，D 档=4 |

映射表中没有的模型 → 整条透传，不产出 Bedrock 侧不存在的头部形状。

**实现性质**：整条颁发 = 解析只取 f6（查表键）与 f5 长度，全部字节重新生成（头部按模板、密文域随机填充且长度保留），重新序列化。上游永远看不到颁发版（回程整串还原），因此密文域无需自洽。

### 3. Redis 存储与还原

- 键：`claude:sigawsb:<sha256(颁发签名b64)>` → value = 原始签名全文（b64）。整串替换式还原，任意改写可逆。
- 单条约 2.6 KB（key 64B + value 1~4 KB，最长观测 17 KB）。日均 10 万 thinking 块、TTL 7 天 ≈ 26 GB 量级，为主要运维成本。
- TTL：沿用 `CLAUDE_SIGID_TTL_HOURS`（默认 168h），不新增环境变量。
- 还原入口：新函数 `RestoreAWSClaudeSignatureIDs`，在 `relay/claude_handler.go` 请求出站处调用（`requestplugin.Egress` 之后、`NewOutboundJSONBody` 之前）。请求中每个 thinking 签名按 sha256 查一次 MGET，命中即整串替换；miss 原样透传（兼容开关上线前的存量会话）。

### 4. 挂载点

- 流式：`relay-claude.go` `HandleStreamResponseData`，`signature_delta` 事件改写 `delta.signature`（位于 `normalizeClaudeStreamEvent` 之后）。
- 非流式：`HandleClaudeResponseData` 的 `RelayFormatClaude` 分支，改写 `content[].signature`（位于 `normalizeClaudeBody` 之后）。
- 还原：`relay/claude_handler.go` 请求出站处新增 `RestoreAWSClaudeSignatureIDs` 调用。
- `PassThroughBodyEnabled` 渠道：回程不做还原，开启本开关时渠道保存校验一并拦截。

### 5. 前端

本期未接入前端（按实施范围要求），开关通过渠道 setting JSON 配置。后续接入时照 `3d873f8c6` 落地 `preserve_claude_signature` 的模式：`channel-mutate-drawer.tsx` 加 FormField 开关、`channel-form.ts` schema/默认值/解析/序列化、七个 locale 文案（说明需写明：需 Redis、与「保留 Claude 思考签名」及请求体透传互斥、仅覆盖 4.x / 5 代模型、5.5 系自动透传）。

### 6. 测试

扩展 `claude_normalize_test.go`。从 `sig_awsb_20261216/` 取 3 条代表性样本内嵌为 fixture（opus-5 含 f24/f27、haiku-4-5 含 f14/f17/f22、opus-4-7 含 f15）：

- 各档位变换后头部字段存在性与 AWSB 样本逐字段一致。
- 往返：变换 → 内存 map 存取 → 还原 → 与原签名逐字节相等。
- 失败语义：解析失败 / Redis 写失败 / 未映射模型 / D 档透传。
- 互斥校验：`ValidateSettings` 两开关同开报错。

### 7. 验证清单

- `relaykit`：`GOWORK=off go build ./...`。
- 根模块：`go build ./relay/... ./common/...` + claude 包测试全绿。
- 无数据库改动、无计费字段触碰 → 不需要三库矩阵与 billing gate。

### 8. 实施时核实点

D 档「透传」依赖一个假设：MAX 侧 5.5 系签名的外层 `f1=4` 与 Bedrock 侧相同。现有报告未做过 MAX vs Bedrock 的 5.5 头部逐字节对照。实现第一步先用真实 MAX 流量核一条；不一致则把 D 档纳入重建。

### 9. 已定默认值（实施中可复核）

| 决策 | 取值 | 理由 |
|---|---|---|
| `f14` / `f15` / 头部 `f5` | 模型级常量（样本内同模型两轮稳定） | 跨请求稳定，不制造新指纹 |
| 密文域 | 随机填充，长度保留 | 上游看不到颁发版，下游无密钥；整条同源比混合来源干净 |
| Redis 键前缀 | `claude:sigawsb:` | 独立命名空间，不依赖其他功能 |
| TTL | 沿用 `CLAUDE_SIGID_TTL_HOURS` | 不新增环境变量 |
| 未映射模型 | 透传 | 不产出不存在的形状 |
