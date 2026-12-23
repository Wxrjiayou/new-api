# Claude thinking 签名 Bedrock 形态对齐 — 实施计划

> 2026-12-17 · 分支 `feat/dev-awsb`（worktree `C:/Users/PC/.codex/worktrees/claude-sig-awsb-1217/new-api`）· 基线 `3d873f8c6`
> 配套设计文档：`claude-sig-awsb-设计文档.md`（同目录）。本文档是它的逐步实施展开：每一步给出**做法、设计思路、原理**，按阶段推进，每阶段结束可独立验证、独立提交。
> **实施状态**：阶段 1–6 与 8 已完成（提交 `4ded3e4e5` / 引擎+Redis / 挂载），阶段 7（前端）按实施范围要求跳过。实施中方案 B 细化为**整条颁发**（方案 C）：密文域随机填充、长度保留，解析面缩至 f6 + f5 长度；头部 f5 按模型取常量。落地详情见 `claude-sig-awsb-开发报告.md`。

## 全局约束（每个阶段隐含遵守）

- JSON 序列化一律走 `common.Marshal` / `common.Unmarshal` / `common.UnmarshalJsonStr`，不直接 import `encoding/json`（测试里可用）。
- 新 Go 代码遵循 AGENTS.md 现代规范：`any`、`for i := range n`、`strings.Cut`、`slices.Contains`。
- 测试断言用 `testify/require`（致命前置）+ `testify/assert`（非致命比对），扩展既有测试文件，不新建测试文件。
- `relaykit/` 改动后必须 `GOWORK=off go build ./...` 独立验证。
- 开发目的统一表述为「形态对齐 / 观察面一致」：签名是 Anthropic 定义的不透明值，其密码学校验只发生在上游；下游的观察面是 base64 解码后的明文 protobuf 头部。本功能使签名明文头部与 Bedrock 侧观察到的形态一致，回程经 Redis 还原原始签名送上游。

## 阶段总览

| 阶段 | 内容 | 交付物 |
|---|---|---|
| 1 | 开关字段与互斥校验 | `AWSBClaudeSignature` 字段 + `ValidateSettings` 两条规则 |
| 2 | protobuf 线格式解析/序列化核心 | `claude_sig_awsb.go` 的 parse/emit + 单测 |
| 3 | 模型模板表与头部重建 | `alignClaudeSignatureToBedrock` + 三个 MAX fixture 往返单测 |
| 4 | Redis 存取层 | `RedisMGet` + 存/取可替换变量 + TTL |
| 5 | 响应侧挂载 | 流式/非流式两处改写 + 归一化裁剪跳过 |
| 6 | 请求侧还原 | `RestoreAWSClaudeSignatureIDs` + `claude_handler.go` 挂载 |
| 7 | 前端接入 | 表单/抽屉/配置标记 + 七语言文案 |
| 8 | 全量验证与收尾 | 构建矩阵、测试全绿、报告 |

依赖关系：2 ← 3 ← 5、6；4 ← 5、6；1 ← 全部。阶段 7 独立于后端，可与 5/6 并行。

---

## 阶段 1：开关字段与互斥校验

### 目标

渠道配置里出现第二个签名开关 `awsb_claude_signature`，与已落地的 `preserve_claude_signature` 语义互补、保存时互斥。

### 设计思路与原理

现有开关轴是一条三档语义：

```
默认（裁剪） ──preserve──► 原样透传 ──awsb──► 形态对齐 + 存储还原
```

- `preserve` 的承诺是「字节不动」；本功能承诺「字节变了但回程可复原」。两者对同一条签名给出矛盾行为，所以必须在保存时拒绝同开，而不是在运行时静默决定优先级——静默优先级会让渠道管理员以为两个功能都在生效。
- 同时拦截 `pass_through_body_enabled` + `awsb`：透传模式下请求体不经 `claude_handler.go` 的转换路径，回程还原调用不存在，下游拿到的对齐签名永远无法还原，第一次多轮回传就会因签名不匹配被上游拒绝。这个组合在保存时就该失败，而不是等到线上 400。
- 字段放在 `ChannelSettings`（渠道 `setting` JSON）里，与 `PreserveClaudeSignature` 同层，无数据库迁移。

### 步骤

1. **`relaykit/dto/channel_settings.go`**：在 `PreserveClaudeSignature` 之后新增字段，注释风格与现有字段一致：

   ```go
   // AWSBClaudeSignature aligns the observable plaintext header of thinking
   // signatures with the Bedrock-side shape on the response path, restoring
   // the original signature on the request path via Redis. It requires Redis
   // and cannot be combined with PreserveClaudeSignature or
   // PassThroughBodyEnabled.
   AWSBClaudeSignature bool `json:"awsb_claude_signature,omitempty"`
   ```

2. **`model/channel.go` `ValidateSettings()`（1160 行起）**：在 `ValidateHTTPTransport` 校验之后追加两条规则：
   - `channelParams.AWSBClaudeSignature && channelParams.PreserveClaudeSignature` → 报错，文案含 `preserve_claude_signature`（便于前端定位）；
   - `channelParams.AWSBClaudeSignature && channelParams.PassThroughBodyEnabled` → 报错，文案含 `pass_through_body_enabled`。
3. **`model/channel_settings_test.go`**：在现有 `TestChannelValidateSettingsRejectsInvalidHTTPTransport` 表驱动风格旁扩一条表：同开报错、透传同开报错、单独开启通过。
4. 验证：`go test ./model -run TestChannelValidateSettings`，`GOWORK=off go build ./...`（relaykit）。
5. 提交：`feat(settings): add awsb_claude_signature channel option with exclusivity rules`

---

## 阶段 2：protobuf 线格式解析/序列化核心

### 目标

新文件 `relay/channel/claude/claude_sig_awsb.go` 内实现两个纯函数：签名解析（提取对齐所需字段）与对齐后重序列化。此阶段不碰 Redis、不碰挂载点。

### 设计思路与原理

**为什么不用 scramble 分支的字节扫描法。** `feat/claude-sig-id-scramble` 用「特征字节 `0x5A 0x24` + UUID 形状」定位 f11 后原地覆盖 36 字节——它能这么做是因为新旧值等长。本功能要把 f11 从 36 字符 UUID 换成 12 位数字，长度变了，protobuf 的 length 前缀随之变化，必须重新序列化。所以解析器按线格式完整遍历，而不是模式扫描。

**解析范围最小化。** 只解析对齐需要的三样东西：

```
顶层:  [f1 varint（可缺失，缺失与显式 0 区分）] f2 msg / f3 varint
f2 内: f1 msg(头部) / f2 12B / f3 12B / f4 48B / f5 密文
头部内: f5 (64B) 与 f6 (模型名文本)
```

其余字段（MAX 侧头部可能出现的 f14/f17、f2 内偶发的重复 f2 等）**读出来但不使用**——因为整个头部会被重建，MAX 侧的头部差异与我们对齐后的形态无关。这一条是整个方案容错性的基石：我们不需要理解 MAX 签名的全部变化，只需要稳定提取五个保留字段。

**解析失败的语义是透传，不是报错。** 签名是上游资产，任何解析不确定性（截断、未知 wire type、长度越界）都意味着「这不像我们见过的任何形态」，此时唯一安全的行为是原样下发——改写一个没把握的签名，回程虽可还原，但对齐形态本身可能就是错的。

**序列化按字段号升序。** 22 条 AWSB 样本的头部字段全部按升序出现（f1,f2,f3,f5,f6,f7,f8,f11,f14,f15,f17,f21,f22,f24,f27），升序是 protobuf 的规范写法，也是观察面一致性的一部分。`claude_normalize.go` 里已有 `encodeTag` / `encodeVarint`（同包），直接复用，不重复定义。

### 步骤

1. 定义解析结果结构（包内私有）：

   ```go
   type signatureParts struct {
       outerF1   uint64 // 顶层 f1；以 hasOuterF1 区分「缺失」与 0
       hasOuterF1 bool
       headerF5  []byte // 头部 64B 字段，原样保留
       headerF6  string // 头部模型名文本，作为模板查表键
       body2     []byte // f2.f2 (12B)
       body3     []byte // f2.f3 (12B)
       body4     []byte // f2.f4 (48B)
       payload   []byte // f2.f5 密文主体
   }
   ```

2. 实现 `parseSignatureParts(raw []byte) (signatureParts, bool)`：
   - 逐字段按 wire type 游走（varint / 64-bit / length-delimited，遇到 3/5 组类型或截断即失败）；
   - 每个目标槽位取**第一个**匹配字段：f2 内 f1（子消息）、长度恰为 12 的 f2、长度恰为 12 的 f3、长度恰为 48 的 f4、f5；
   - 头部内提取 f5（64B，长度不符即失败）与 f6（UTF-8 文本）；
   - 任一必需槽位缺失或形状不符 → `ok=false`。
3. 实现 `buildBedrockHeader(entry bedrockModelEntry, parts signatureParts, now int64) []byte`：按升序拼接头部字段（f1=20, f2=1, f3=2, f5=保留, f6=映射名, f7=模板值, f8="thinking", f11=12 位数字, 然后按档位追加 f14/f15/f17/f21/f22/f24/f27）。f11 的生成独立成 `newSignatureID12() string`（`crypto/rand` 取 12 个 `0-9` 数字，允许前导零）。
4. 实现 `serializeSignature(entry, parts, now) []byte`：`[可选 f1] + f2{ 新头部, body2, body3, body4, payload } + f3=1`。注意顶层 f1 仅当模板指定时输出（见阶段 3 的模板表——`opus-5` 输出 f1=2，其余档位不输出）。
5. **单测**（追加到 `claude_normalize_test.go`）：用三条 MAX fixture（见附录 B）做解析断言——提取出的 `headerF6` 分别为 `claude-sonnet-4-6` / `claude-opus-4-7` / `claude-opus-5`，`body2/3/4` 长度为 12/12/48；再构造截断字节、错误 wire type、缺 f4 的输入断言 `ok=false`。
6. 验证：`go test ./relay/channel/claude -run TestParseSignature`。
7. 提交：`feat(claude): add thinking signature wire-format parser for Bedrock alignment`

---

## 阶段 3：模型模板表与头部重建

### 目标

一张查表驱动的模板结构，把「哪个模型、对齐成什么头部形态」集中成单一事实来源；并完成端到端的单签名对齐函数。

### 设计思路与原理

**为什么查表而不是 switch。** 模板条目有 8 个维度（输出模型名、外层 f1、头部 f7、四个档位附加字段），且实测数据表明**同一档位内部也有差异**——例如 opus-5 外层 f1=2 而 sonnet-5 无外层 f1；opus-5 头部 f7=1 而 sonnet-5 f7=0。按「档位 + 特例」组织会把这些差异散落在分支里；按模型一行一条让每个值都有样本出处，后续新增模型只是加一行。

**查表键用签名自带的 f6，不用请求模型名。** MAX 侧 4.x/5 代签名的头部 f6 恒为规范模型名（已用 `sig_reuse` 六个模型的 fixture 验证），而 5.5 系/fable 系签名**没有 f6**。这样「头部有无 f6」本身就完成了分档：无 f6 → 天然落入透传档，不需要按请求模型名猜格式；多模型渠道、模型映射、改名渠道都不影响判定。

**f14 按模型取值，不用全局常量。** 样本统计显示 f14 的 3 个取值与模型一一对应（opus-4-6 / sonnet-4-6 / haiku-4-5 各一个，且同模型两轮请求值相同）——它更像账号×模型派生物而非账号级常量。查表让每个模型的 f14 固定为其样本值，跨请求稳定，不会制造新指纹。

**f11 每次随机生成 12 位数字。** 观察 22 条 AWSB 样本，f11 在同一账号内为同一 12 位数字（`339104877751`），语义上接近账号级标识。设计文档已决定按响应随机生成（与 MAX 侧 f11 逐响应变化的语义对齐，避免与观察样本的账号值耦合）。若后续希望完全复刻观察值，只需把 `newSignatureID12()` 换成返回常量——这是实现出来后再决定也不影响接口的单点。

**f21 用当前 Unix 秒。** 样本中 f21 落在请求发出后 4~10 秒，语义即时间戳；取响应处理时刻的 `time.Now().Unix()` 即可，无需模拟延迟。

### 模板表（单一事实来源，值全部来自 22 条样本实测）

```go
type bedrockModelEntry struct {
    wireF6    string  // 对齐后头部 f6 文本
    wireF1    uint64  // 顶层 f1；hasF1=false 时不输出
    hasF1     bool
    headerF7  uint64  // 头部 f7
    shape     string  // "a" | "b" | "c"，决定附加字段集
    field14   []byte  // 仅 shape a
    field15   string  // 仅 shape b/c
}

var bedrockModelTable = map[string]bedrockModelEntry{
    "claude-haiku-4-5":          {wireF6: "claude-haiku-4-5-20251001", headerF7: 0, shape: "a", field14: haikuF14},
    "claude-haiku-4-5-20251001": {wireF6: "claude-haiku-4-5-20251001", headerF7: 0, shape: "a", field14: haikuF14},
    "claude-opus-4-6":           {wireF6: "claude-opus-4-6",   headerF7: 0, shape: "a", field14: opus46F14},
    "claude-sonnet-4-6":         {wireF6: "claude-sonnet-4-6", headerF7: 0, shape: "a", field14: sonnet46F14},
    "claude-opus-4-7":           {wireF6: "claude-opus-4-7",   headerF7: 0, shape: "b", field15: uprofConst},
    "claude-opus-4-8":           {wireF6: "claude-quince",     headerF7: 0, shape: "b", field15: uprofConst},
    "claude-opus-5":             {wireF6: "claude-honey",      headerF7: 1, shape: "c", field15: uprofConst, wireF1: 2, hasF1: true},
    "claude-sonnet-5":           {wireF6: "claude-saffron",    headerF7: 0, shape: "c", field15: uprofConst},
}
```

附加字段按 shape 展开（字节常量见附录 A）：

- shape a：`f14(16B) + f17=1 + f21 + f22=2`
- shape b：`f15 + f21`
- shape c：`f15 + f21 + f24(58B) + f27(96B)`

### 步骤

1. 落地 `bedrockModelEntry` / `bedrockModelTable`（常量十六进制字面量直接内嵌，来源注释指向 `awsb-claude-response-signatures.md`）。
2. 实现 `alignClaudeSignatureToBedrock(sig string, now time.Time) string`：
   - base64 解码失败 / 解析失败 / `headerF6` 不在表内 → 原样返回；
   - 查表 + `buildBedrockHeader` + `serializeSignature` → 重新 base64 编码返回。
3. **单测**：三条 fixture 各断言——对齐后解码，头部字段存在性与 AWSB 样本一致（A 档有 f14/f17/f22 无 f15；B 档有 f15 无 f14/f17/f22；C 档有 f15+f24+f27，opus-5 有外层 f1=2、sonnet-5 无）、`f2.f2~f5` 与原签名逐字节相等、f6 等于映射名、f11 为 12 位数字、f7 等于模板值。另断言：无 f6 的签名（构造 18 字节裸头）原样返回；f6=`claude-fable-5-1`（不在表内）原样返回。
4. 验证：`go test ./relay/channel/claude -run TestAlignClaudeSignature`。
5. 提交：`feat(claude): rebuild thinking signature plaintext header per Bedrock-observed model table`

---

## 阶段 4：Redis 存取层

### 目标

对齐后签名的存取通道：写入（响应侧用）与批量读取（请求侧还原用），以及可在测试中替换的接缝。

### 设计思路与原理

**键为什么是对齐后签名的 sha256，而不是内容寻址的其他形式。** 还原的唯一输入是客户端回传的字符串。客户端（以及中间可能存在的其他中转）对签名是逐字透传的，所以「回传字符串 → sha256 → 查表」是最短路径，不依赖任何解析。整串原文作为 value，让还原与改写方式完全解耦——未来调整对齐规则（比如换模板），历史会话依然能还原，只要 TTL 未过期。

**为什么加 RedisMGet 而不是循环 RedisGet。** 一次请求的 messages 里可能携带多个 thinking 块；每个块一次往返会把 Redis 延迟乘以块数。MGET 一次取回，缺失键以空串占位（go-redis 对 nil 返回 nil，转成 ""）。该函数与同族 `RedisSet`/`RedisGet` 一致：不检查 `RedisEnabled`，直接解引用 `RDB`，所以 gate 必须在调用方——这个约定在 scramble 分支上已经验证过，保持一致。

**TTL 沿用 `CLAUDE_SIGID_TTL_HOURS`。** 语义相同（「一个会话可能挂多久」），不引入第二个环境变量让运维猜哪个管哪个。

### 步骤

1. **`common/redis.go`**：新增 `RedisMGet(keys []string) ([]string, error)`——`RDB.MGet(ctx, keys...).Result()`，把每个 `redis.String` 转成字符串，nil → `""`，顺序与入参一致。
2. **`claude_sig_awsb.go`**：
   - 常量：`sigAWSBKeyPrefix = "claude:sigawsb:"`、`defaultSigTTLHours = 168`（复用 scramble 分支已验证的取值与注释理由）；
   - 可替换接缝：`var sigAWSBSave = common.RedisSet`、`var sigAWSBLoad = common.RedisMGet`（测试换内存 map，不需要真实 Redis）；
   - `func sigAWSBTTL() time.Duration`（读 `CLAUDE_SIGID_TTL_HOURS`，非正数回退默认）；
   - `func storeAlignedSignature(original, aligned string) bool`：`sigAWSBSave(prefix+sha256hex(aligned), original, ttl)==nil` 时返回 true；
   - `func shouldAlignClaudeSignature(info *relaycommon.RelayInfo) bool`：`info != nil && info.ChannelMeta != nil && info.ChannelSetting.AWSBClaudeSignature && common.RedisEnabled`。
3. **单测**：`RedisMGet` 的空串占位语义（用 miniredis 或接缝替换均可——若 `common` 包已有 miniredis 依赖则用之，否则仅在 claude 包测接缝替换）；`storeAlignedSignature` 写失败返回 false。
4. 验证：`go build ./common/...`，`go test ./relay/channel/claude`。
5. 提交：`feat(common,claude): add Redis batch read and aligned-signature store helpers`

---

## 阶段 5：响应侧挂载

### 目标

流式与非流式两条响应路径上，thinking 签名在出站前完成对齐与存储。

### 设计思路与原理

**挂载点选在归一化之后。** `normalizeClaudeBody` / `normalizeClaudeStreamEvent` 里的签名裁剪（`stripMaxSignatureFields`，去 f14/f17/f22）与本功能的改写是两件事：裁剪服务于「看起来像官方 API 直连」，对齐服务于「头部字段形态与 Bedrock 观察一致」。当对齐开启时，签名会被整体重建，裁剪步骤是多余的重复序列化——所以把归一化函数的 `preserveSignature` 参数改为 `PreserveClaudeSignature || AWSBClaudeSignature`，语义即「签名交给了后续处理，归一化别动它」。这三处调用点（`relay-claude.go` 的 124/420/489 行附近）改动各一行。

**为什么非流式挂载点在 `case RelayFormatClaude` 内。** 对齐只对 Claude 格式的响应体有意义（OpenAI/Gemini 格式会把 thinking 块转成各自的结构，signature 字段的呈现位置不同，不在本期范围）。`responseData` 在该分支已经过归一化与 req_id 剥离，在其上做 sjson 路径改写与其他步骤同构。

**流式逐事件处理的原因。** SSE 的 `signature_delta` 事件在密文分片之外独立出现一次（完整签名一次性下发），逐事件改写 `delta.signature` 与现有 `normalizeClaudeStreamEvent` 对该事件的处理完全同构。`closeTruncatedClaudeStream` 合成的兜底事件只有 `message_delta`/`message_stop`，不携带签名，无需挂载。

**存储写失败的语义。** `storeAlignedSignature` 失败 → 不对齐，原样下发。理由：写失败的签名在回程时查不到映射，若坚持下发对齐版，多轮回传必 400；原样下发只是放弃一次对齐，无损。

### 步骤

1. **`claude_sig_awsb.go`**：实现两个改写函数（gjson/sjson 风格，与现有代码对称）：
   - `alignClaudeBodySignatures(data []byte) []byte`：遍历 `content`，`type==thinking && signature!=""` 的块，`alignClaudeSignatureToBedrock` 成功且存储成功才替换；
   - `alignClaudeStreamSignature(data string) string`：`delta.type=="signature_delta"` 时同上。
2. **`relay-claude.go`**：
   - 三处 `preserveSignature` 实参改为 `info.ChannelSetting.PreserveClaudeSignature || info.ChannelSetting.AWSBClaudeSignature`；
   - 非流式 `case RelayFormatClaude`：`stripClaudeUpstreamReqID` 之后追加 `if shouldAlignClaudeSignature(info) { responseData = alignClaudeBodySignatures(responseData) }`；
   - 流式 `HandleStreamResponseData`：`stripClaudeStreamUpstreamReqID` 之后追加 `if shouldAlignClaudeSignature(info) { data = alignClaudeStreamSignature(data) }`。
3. **单测**：
   - 非流式端到端（仿 `TestClaudeThinkingSignatureReplay` 的骨架）：`HandleClaudeResponseData` 开启 awsb 后，`content[].signature` 变为对齐形态（断言头部字段），且内存 map 中出现 `sha256(新签名)→原签名`；
   - 流式端到端：`signature_delta` 事件出站后签名已对齐，非签名事件逐字节不变；
   - Redis 关闭（`common.RedisEnabled=false`）时签名原样透传；
   - 写失败注入（接缝替换为返回 error）时签名原样透传。
4. 验证：`go test ./relay/channel/claude -run TestAlign`。
5. 提交：`feat(claude): align thinking signatures on the response path behind awsb_claude_signature`

---

## 阶段 6：请求侧还原

### 目标

客户端回传的对齐签名在出站上游前恢复为原始字节，多轮 thinking 校验无损。

### 设计思路与原理

**入口函数独立命名 `RestoreAWSClaudeSignatureIDs`，不与 preserve/scramble 耦合。** 本分支没有 scramble 代码，还原查表只有一个命名空间；独立命名让函数签名如实反映行为，也给未来合并 scramble 时留出并排调用的余地（两个还原可以串联，各自 miss 各自透传）。

**调用点在 `requestplugin.Egress` 之后、`NewOutboundJSONBody` 之前（`relay/claude_handler.go:126-131`）。** 放 Egress 之后是因为请求插件可能注入/改写 messages（签名随之移动），放序列化之前是因为还原操作在 `jsonData []byte` 上做 gjson/sjson 改写——与去程的改写方式完全对称，也绕开了 `ClaudeMessage.Content` 为 `any`、`ParseContent()` 返回副本导致就地修改不生效的结构问题（scramble 分支用实测换来的教训，直接沿用结论）。

**无条件调用、miss 透传。** 还原函数不读渠道开关：会话可能在上一个计费周期由开启对齐的渠道服务，这一轮换到未开启的渠道——映射仍然有效，还原仍然正确；反之 miss（历史会话、TTL 过期、客户端缓存的旧签名）时原样透传，行为退化为「不做还原」，与功能上线前的世界完全一致。这是整个功能失败语义的最后一环：**宁可不动，也不下发一个无法还原的值**。

**一次 MGET。** 先遍历 `messages[*].content[*]`（`type==thinking`）收集所有签名的 sha256 键，再一次 `sigAWSBLoad` 批量取回，命中的按路径整串替换。

### 步骤

1. **`claude_sig_awsb.go`**：实现 `restoreClaudeBodySignatureIDs(data []byte) []byte` 与对外入口 `RestoreAWSClaudeSignatureIDs(data []byte) []byte`（入口含 `common.RedisEnabled` 短路，与 scramble 分支修过的 nil-client 教训对齐）。
2. **`relay/claude_handler.go`**：Egress 调用与 `logger.LogDebug` 之间插入 `jsonData = claude.RestoreAWSClaudeSignatureIDs(jsonData)`。
3. **单测**：
   - 往返闭环：非流式响应 → 对齐 → 把对齐后的 content 塞进下一轮请求 → `RestoreAWSClaudeSignatureIDs` → 与原始签名逐字节相等（扩展 `TestClaudeThinkingSignatureReplay` 的骨架，放在同一测试函数内或紧邻的新用例）；
   - 多块往返：两条 thinking 块各自还原正确（验证批量 MGET 的顺序对应）；
   - miss 透传：未存过的签名原样返回；
   - Redis 关闭：直接返回原 data。
4. 验证：`go test ./relay/channel/claude -run TestRestore`；`go build ./relay/...`。
5. 提交：`feat(relay): restore aligned thinking signatures on the request path via Redis`

---

## 阶段 7：前端接入

### 目标

渠道编辑抽屉出现第三个签名开关，配置能保存、回显，并让「请求与响应」分组徽标感知新配置。

### 设计思路与原理

完全复用 `3d873f8c6` 落地 `preserve_claude_signature` 时打通的链路——同五个文件、同样的接线点，新增字段等于照抄模式换名字。类型门槛沿用 `type === 14`（Claude 渠道）：功能实现位于 `relay/channel/claude`，对其他类型渠道无效，表单上不出现可避免「开了没效果」的困惑。

互斥的后端校验已就位（阶段 1）；前端不做跨开关联动禁用（现有 preserve 与 force_claude_format 之间也没有联动禁用，保持一致的最小实现），保存时后端报错由表单错误提示呈现。

### 步骤

1. **`web/src/features/channels/lib/channel-form.ts`**（五处，对照 preserve 的行号）：
   - schema：`awsb_claude_signature: z.boolean().optional()`（269 行区）；
   - 默认值两处：`awsb_claude_signature: false`（479、534 行区）；
   - 解析：`awsb_claude_signature: parsed.awsb_claude_signature === true`（565 行区）；
   - 序列化：`awsb_claude_signature: formData.type === 14 && formData.awsb_claude_signature === true ? true : undefined`（722 行区）。
2. **`web/src/features/channels/components/drawers/channel-mutate-drawer.tsx`**：
   - 字段清单加 `'awsb_claude_signature'`（341 行区，preserve 之后）；
   - preserve 的 `FormField`（2208 行区）之后新增同构 `FormField`，`disabled={sensitiveLocked}`。
3. **`web/src/features/channels/lib/channel-configuration.ts`**：`requestProcessing.fields` 加字段名（68 行区）；`requestProcessing` 布尔条件加 `(values.type === 14 && values.awsb_claude_signature) ||`（175 行区）。
4. **七个 locale 文件**（`en/fr/ja/ru/vi/zh-TW/zh.json`）：按 preserve 键的相邻位置加两条——

   | 键 | en | zh |
   |---|---|---|
   | `Align Claude thinking signatures with Bedrock` | Align Claude thinking signatures with Bedrock | Claude 思考签名对齐 Bedrock 形态 |
   | `Rebuilds the plaintext header of thinking signatures to match the Bedrock-observed shape and restores the original on the way back. Requires Redis. Cannot be combined with Preserve Claude thinking signatures or body passthrough. Covers 4.x and 5-series models; newer no-header formats pass through unchanged.` | （同文） | 将思考签名明文头部重建为 Bedrock 侧观察到的形态，回传时经 Redis 还原原始值。需 Redis。不可与「保留 Claude 思考签名」或请求体透传同时开启。覆盖 4.x 与 5 系模型；无头部的更新格式原样透传。 |

   其余五种语言先用英文源串（沿用 preserve 仅补 en/zh 的既有惯例，其余回退英文）——但 preserve 提交实际补全了七语言，本阶段同样用 `bun run i18n:sync` 生成后人工校对 en/zh 之外五语的译文。
5. **前端测试**：`channel-configuration.test.tsx` 现有 `test.each([false, true])('Claude signature preservation toggles independently...')`（1670 行区）旁复制一条同构用例：断言新开关独立切换、保存 payload 含 `awsb_claude_signature`。
6. 验证：`bun run test -- channel-configuration`（或项目既有测试命令）；`bun run i18n:sync`。
7. 提交：`feat(web): expose awsb_claude_signature channel toggle`

---

## 阶段 8：全量验证与收尾

### 步骤

1. 后端矩阵：
   - `GOWORK=off go build ./...`（relaykit 独立构建）；
   - `go build ./relay/... ./common/...`；
   - `go test -count=1 ./relay/channel/claude ./common ./model`。
2. 行为冒烟（可选但推荐）：本地起服务，配置一个开启 `awsb_claude_signature` 的真实 MAX 渠道，非流式 + 流式各跑一轮带 thinking 的对话，第二轮回传后确认上游不返 `Invalid signature in thinking block`，且 `redis-cli` 中 `claude:sigawsb:*` 键存在、TTL 正确。
3. 5.5 系核实点（设计文档 §8）：对真实 MAX 渠道请求 `claude-sonnet-5-5`（或任一 5.5），取回签名解码，比对顶层 `f1` 是否为 4、头部 18 字节形态。与 AWSB 样本一致 → D 档透传成立，收尾；不一致 → 在 `bedrockModelTable` 增加对应条目（表结构已为此预留，属加一行的工作量）。
4. 撰写开发报告 `claude-sig-awsb-开发报告.md`（沿用 `3d873f8c6` 报告的结构：配置与行为表、实现清单、验证记录表、未覆盖部分），连同本计划与设计文档一起随分支提交。
5. 提交：`docs: add awsb signature alignment dev report`

---

## 风险与评审焦点（评审者重点看这五处）

1. **还原 miss 静默退化**：TTL 过期 / Redis 换实例 / `maxmemory-policy=allkeys-lru` 回收，都会让回传签名原样透传到上游并 400。预期行为：miss 不报错、不重试、透传（与 scramble 分支一致的取舍），运维文档须写明独立 DB 约束。→ 阶段 6 单测覆盖 miss 分支；运维约束写进开发报告。
2. **重复 f2 的 MAX 签名**（实测 sonnet-5 R1 出现 `[f1, f2(85B), f2(12B), f3, f4, f5]`）：解析器按「长度匹配的第一个」取槽位，多余字段丢弃。预期行为：重建成功且不报错。→ 阶段 2 单测加入该 fixture 变体。
3. **对齐决策依赖 f6 存在性**：若上游未来在 5.5 系签名里也加入 f6，新签名会被误入查表流程；未命中表时原样透传，行为安全。→ 无需处理，评审时确认该退化路径即可。
4. **非流式多 thinking 块部分成功**：同一体内第一块对齐成功、第二块存储失败时，响应体内两种形态并存。预期行为：允许（每块独立决策），不做整体回滚——整串还原机制下这不会造成回程问题。→ 阶段 5 单测加一条两块混合用例。
5. **f11 随机值与观察样本常量值的形态差**：观察到的 AWSB f11 为账号级常量，我们按响应随机。若检测方对同一账号做 f11 频次分析，随机值可见差异。预期行为：可接受（f11 形态仍为 12 位数字文本）；如需收紧，`newSignatureID12()` 单点替换为常量即可。→ 评审时由渠道运营确认。

---

## 附录 A：模板字节常量（全部来自 22 条 AWSB 样本实测）

```
f14 (16B, 按 shape a 模型):
  opus-4-6:    0c73d7bfa6533e3b0f0e0ecc720d478f
  sonnet-4-6:  3506aa884c83dd7b0308aace5f32ffef
  haiku-4-5（两 ID 共用）: 3dab43ccb51bf2af0435a7b22e2b81a8

f15 (shape b/c 共用, 30 字符文本):
  uprof_011ChQg2XzHwDwNzWK3JN7S2

f24 (58B, shape c, opus-5/sonnet-5 共用):
  080410001a0ca8868e19d61651e59050101d200132041271cf253a043833238a
  42043833238a4a043833238a50005a04ecee8d55600268017000

f27 (96B, shape c, opus-5/sonnet-5 共用; f27.f1 文本为 prefix_before_block_v1):
  0a167072656669785f6265666f72655f626c6f636b5f76311220aa7eb250dc24
  04779b33c89a4783f714abd11a132ca65e81953b2ce8a559af6822003220c2c0
  13c86a9c92e22f966f3d8617768f8b7a44c902adcc097bfa1e098afb4e1f4809

头部公共字段: f1=20, f2=1, f3=2, f8="thinking"
档位附加: a = f14+f17=1+f21+f22=2; b = f15+f21; c = f15+f21+f24+f27
f21: 当前 Unix 秒; f11: 12 位随机数字文本; 顶层 f3=1
```

## 附录 B：单测 fixture（MAX 侧实测签名，base64）

```
sonnet-4-6 (tier A 键, 827B):
ErYGCosBCBAYAipAnzuyVLW71jbHzGLs2QELA/7DmsKWdIkVQ4Xi8seYelBpEvz/HeIP54dMEj6HiESCRR6dC5+ia6g5jgFdOCSKlzIRY2xhdWRlLXNvbm5ldC00LTY4AEIIdGhpbmtpbmdaJDQ5ZWJmOWYwLWE3MmEtNDQ2MC04YWNjLWI2OGZlYmY1NzcwZBIMEH7Scq1O9V6ZFmvLGgwegyM4lQKxhF5pF6UiMDk4YHCcxJ2c+1ZYCzlxFNAHFMLAFWe7RDGxKxwjMkP93akHY9hINF9KmCk3sWm/CSrXBBT8OsCho3XcWF6xAK7kPcKdZh+vZYH2lg2sWVu9qkiIPrDpaAkGf25QFj7J2r/oF/y63FTG+MGbOBOlChghmh6qtlUhSjao3a+HGAB6iw4hHe+NRz7MH0p4fQcPO+30OBQ/ChhIQpG1gJ6HoUpdQOpT5Ux9VZ/zZdWv6Bkkp7IZKEsjGfKMfvm6LuTz3vly3PiOQII4OwY1XARG90VzEOQw+WTqpA5GZedNlKfMPg/gX+LteGvVpyXlKosVqM3bGDKKKekMfawODSWkQzwH4QoKyHxURbz6qeZbGhDRcteZqUjgQvpzjlfgCWGwJ0+I+vwRg42le/f/ZcOAsuUzmGnuXDRA95K8t76wP8mA6oXjEyrzPY/NWrDfA1/Mi3ho15rzfHLnHwEmq9Mp7Ez9njdOV6BhuKsRVJX0xyscOFUIf/e2m5UGVEwpK+ph3ugrZ6Xlyh7Ap+PHs2RZ9ZwhVseUfXJIlB4bFIqKoveSKhV5hjaxnJIW8Zx1MLmjn7lSEqYwpUInbpL8rQgb+NOcxaGFdsmxXQ3LmSBUsFSpV3FKfrNX4IWJt6Sj0Rxn8vvRuPqQi9yMLnNm6tKR/WPSzOxof5S7o6TzLdjWhQvfKOyODhKO+oQq/qtx5PEWrh32fH1VkfgKZqZRBWdQ6zPgfAjB676ux1iDkY2q6V3XU+7BgRSS0GT4zWoSiIMkAVrW3ZFVL01xBP57JohVGfbHgEvixXeaR1arxrbN0P7cbkd8RdbO8vyMFKGVdS2pLHmof05AAET32On8vh3fz0zIjWddRgNDrAO5GAE=

opus-4-7 (tier B 键, 363B):
EuYCCokBCBAYAipAFHkWczTfnKSK/O1EcaZ2SWVGFFr+i3BcNv9t0UOQuk5wSefVb10THS1mAY27BdHQHqHGWVv8AAWl1a1ZVcy7/DIPY2xhdWRlLW9wdXMtNC03OABCCHRoaW5raW5nWiRlZGZhMzA5YS0wMDk0LTQyYzctODhlMi02MGIwYzQ2ZmUyMTQSDPTIO/O2Uhn37PO11xoMrsmdDGFSFDhZfqF2IjAe0nw0AWz962NfZPG2JZpMrRh5VI4q0bXUeZv01cQQccPDrSPtHFivVmjvBOaO/BEqiQG4s6Z7u3G/9BtLESYiacqYNms76AqAVJ9zbN/0ebMVqXkC609XebFGzzjuP6YWDQ+BJupWm98LR8OanS/Q4vj4ViQfjfMPNflZFDBfo/giOMsYL3FDAsr+BzzfjLOGdL4YkXXrRkx+YfvCDMkjthUuu7qtkcUOZ4vs5ezFc4HQ070yTa97pUn6ZBgB

opus-5 (tier C 键, 368B, 顶层自带 f1=2):
CAISjQIKhwEIEBgCKkCLKzJIQMJMQ3HbKP6cMhtUFwYi7tCOJ4QxZVhBI19UfpkW3Aq9gLobeQiB+8OhPookmH/pz/Y3QQTmJVLS9zqXMg1jbGF1ZGUtb3B1cy01OAFCCHRoaW5raW5nWiQxM2NjMTU1NS0zY2U4LTRiOWItYjgzZS1lM2I5NzFlOTgzNmESDHLzVoPyyGWta7m7NRoMC4NOXlarGYg04M9sIjCHg8IjSK1ihEqi4o4rEo28rKkB0Lf/SEAqV6I6erSDgZ9g4XKipu7X1Mgkq2zGofcqM1iL9B4Z+Tg1/Z1CY6fcNngdLC5GShKG2Dz2WpP+AyobgTyOxFrTsxVrrJ9uIZ7RJRXoKRgB
```

（来源：`sig_reuse/claude-sonnet-4-6_p1` / `claude-opus-4-7_p1` / `claude-opus-5_p1` 的 `R1_新对话.sig00.b64`，未提交仓库的采集目录。）
