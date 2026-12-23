# Claude thinking 签名 Nonce 随机化 — 开发总结

## 一句话

在网关侧把 Claude thinking 签名里明文存放的 UUIDv4 nonce 每次下发都换成全新随机值，客户端回传时再精确还原，让下游按整条签名做的 sha256 去重失效，而上游收到的仍是原始字节。

## 背景

上游 Claude 渠道返回的 thinking 签名是一个 AEAD 加密信封：

```
明文 header（protobuf） + 密文 + 16 字节 tag
       ↑
   field 11 = UUIDv4 nonce
```

下游中转站会拿整条签名算 sha256 做重复检测，同一签名出现两次就判定「签名复用」并告警或限流。签名本身每次对话都不同，但只要对话继续、历史 thinking 块被回传，同一签名就会反复出现。

## 实测确认的约束

这些结论都是对真实请求验证过的，后面所有设计都建立在它们之上。

| 结论 | 依据 |
|---|---|
| `f11` 参与 AEAD 认证，改一位上游立刻 `400 Invalid signature in thinking block` | 对 `coo复签` 渠道实测 |
| `f11` 是标准 UUIDv4：连字符固定在 8/13/18/23，位 14 恒为 `4`，位 19 恒在 `8/9/a/b` | 18/18 样本一致 |
| 结构固定 6 bit，其余 122 bit 是原始随机熵，**没有空闲位** | 位级统计 |
| 新格式模型（`-5-5` 系列）header 只有 16 字节，**根本没有 `f11`** | 签名结构解析 |
| 外层字段 14/17/22 可安全剥离，生产早已在做 | `relay/channel/claude/claude_normalize.go` |
| 只改 1 个 base64 字符，SHA-256 的 64 个 hex 位里有 59 位变化 | 雪崩效应实测 |

### 修改明文字段对整条 sha256 的影响

样本：`sig_models/claude-fable-5/coo复签/artifacts/R1*.b64`，3196 字符 / 1875 字节。

| 改动 | 新长度 | sha256 |
|---|---|---|
| 原始 | 3196 | `412f917a0684cc373a9411f9c5250ffb…` |
| 删除 f6 模型名 | 3172 | `6c1c0511549435197dcbab43…` |
| f6 换成 `claude-opus-5` | 3196 | `45de6c4a7cc726cb7a1cb0a9…` |
| 只改 1 个 base64 字符 | 3196 | `e36fcfac272759e04e274168…` |

结论：只要字节真的变了，哈希必然变；等长改写也完全够用。

## 方案选择

### 为什么放弃「标志位 + 多种算法」

最初的设想是用签名里的某个固定位置存一个标志，标识这次用的是第几种变换，回程据此还原。这条路走不通，原因是空间不够：

- 要保持 `version=4`，可用的标志位只有 variant 的 2 bit 加上 version 的半字节，而且一旦动用就破坏了 UUIDv4 的格式合法性
- 5 种变换重放 2 次撞车率 20%，3 次 52%
- 15 种为 6.7% / 19%
- 60 种（version + variant）仍有 1.6% / 4.9%

更根本的是信息论问题：**随机化 + 可逆 + 等长，在无状态方案里不可能同时成立**。122 bit 本来就是原始随机熵，没有可借用的冗余位。

### 最终方案：Redis 映射表

有状态之后这个上限就消失了：每次下发生成全新 UUIDv4，格式 100% 合法，重放撞车概率约 2⁻¹²²，不需要标志位、不需要密钥表，代码也更简单。

```
上游响应 ──► 定位 f11 ──► 生成新 UUIDv4 ──► SET redis ──► 覆盖 36 字节 ──► 下发
                                                                             │
下游回传 ──► 收集所有 f11 ──► MGET redis ──► 命中则覆盖回原值 ─────────────► 上游
```

关键实现性质：**36 字符换 36 字符**。protobuf 的 length 前缀不变，密文和 tag 完全不碰，不需要重新序列化。

## 数据设计

```
KEY     claude:sigid:<生成的新 UUID>
VALUE   <原始 UUID>
TTL     默认 7 天，环境变量 CLAUDE_SIGID_TTL_HOURS 可覆盖
```

单条约 180 B（key 36 + value 36 + Redis 自身开销约 110 B）。按日签发 10 万条估算，TTL 7 天约 126 MB，30 天约 540 MB。

## 实现清单

分支 `feat/claude-sig-id-scramble`，提交 `57f74e844`，10 个文件、587 行新增。

### 渠道开关

`relaykit/dto/channel_settings.go` — `ChannelSettings` 新增：

```go
ScrambleClaudeSignatureID bool `json:"scramble_claude_signature_id,omitempty"`
```

默认关闭。`relaykit/` 是独立模块，改完需 `GOWORK=off go build ./...` 验证。

### 签名改写引擎

新文件 `relay/channel/claude/claude_sig_scramble.go`：

| 函数 | 职责 |
|---|---|
| `locateSignatureID` | 扫描 `0x5A 0x24`（field 11, wire type 2, length 36）后紧跟 36 字节且形状匹配 UUIDv4 的位置 |
| `isSignatureIDText` | 校验连字符位、version 半字节为 `4`、variant 高 2 位在 `8/9/a/b`；接受大小写 hex |
| `newSignatureID` | `crypto/rand` 生成 16 字节，置 version/variant 位，格式化成 36 字符 |
| `overwriteSignatureID` | 原地覆盖 36 字节，越界即返回 |
| `scrambleSignatureID` | base64 解码 → 定位 → 写 Redis → 覆盖 → 重新编码 |
| `scrambleClaudeBodySignatureIDs` | 非流式响应体，遍历 `content[].signature` |
| `scrambleClaudeStreamSignatureID` | 流式 `signature_delta` 事件 |
| `restoreClaudeSignatureIDs` | 请求体，单次 MGET 批量还原 |
| `RestoreSignatureIDs` | 对外入口，内含 gate |

#### 新 UUID 的生成算法

```go
func newSignatureID() (string, bool) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", false
	}
	b[6] = (b[6] & 0x0F) | 0x40 // UUID version 4
	b[8] = (b[8] & 0x3F) | 0x80 // RFC 4122 variant
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), true
}
```

三步：

1. **取随机源** — `crypto/rand`，不是 `math/rand`。前者读操作系统 CSPRNG（Windows 上走 `BCryptGenRandom`），后者是可预测的伪随机。nonce 参与 AEAD 认证，必须用密码学随机源。
2. **覆写 6 个固定位** — 这是 UUIDv4 规格要求，也是让新值与原始值形状一致的关键：

   | 字节 | 位运算 | 效果 |
   |---|---|---|
   | `b[6]` | `(b[6] & 0x0F) \| 0x40` | 清高 4 位填 `0100` → 第 13 个 hex 字符恒为 `4` |
   | `b[8]` | `(b[8] & 0x3F) \| 0x80` | 清高 2 位填 `10` → variant 落在 `8/9/a/b` |

   正好对应 `isSignatureIDText` 校验的两个条件；也正是这层保证，回程才能在改写后的签名里重新定位到它。
3. **格式化** — `%x-%x-%x-%x-%x` 配 `4/2/2/2/6` 字节切分，输出 `8-4-4-4-12` 共 36 字符，与 `signatureIDLength = 36` 对齐。

**熵**：128 − 6（version 4 bit + variant 2 bit）= 122 bit 真随机。撞上已生成值的概率约 2⁻¹²²；按生日界需生成约 2⁶¹ 条才有一半概率碰撞。

**失败语义**：`rand.Read` 出错时返回 `("", false)`，调用方随即原样返回原始签名，不下发新值——没有对应 Redis 记录的新 UUID 回程还原不了，上游必然 400。

这里不读取原 UUID 的任何信息，纯独立生成。原值已整条存进 Redis 的 value，生成端无需保留任何原值特征，这也是有状态方案比标志位方案简单的地方。

定位用「特征字节 + UUID 形状双重校验」，比完整遍历 protobuf 简单得多，误判概率可忽略。

引擎与存储解耦：`signatureIDSave` / `signatureIDLoad` 两个包级变量默认指向 `common.RedisSet` / `common.RedisMGet`，测试里换成内存 map 即可，不需要真实 Redis。

### Redis 批量读

`common/redis.go` 新增：

```go
func RedisMGet(keys []string) ([]string, error)
```

缺失键返回空串占位。与同族的 `RedisSet` / `RedisGet` 一致，**不检查 `RedisEnabled`**——它们都直接解引用 `RDB`，未启用时会 panic，所以 gate 必须在调用方。

### 去程挂载

`relay/channel/claude/relay-claude.go`，两处：

- **流式**：`shouldNormalizeBody` 分支之后、`stripClaudeStreamUpstreamReqID` 之前
- **非流式**：`case types.RelayFormatClaude` 中同样位置

都排在 `stripMaxSignatureFields` 之后——先剥外层字段 14/17/22，再随机化 11。

### 回程还原

落点在 `relay/claude_handler.go`，`requestplugin.Egress` 之后、`NewOutboundJSONBody` 之前：

```go
jsonData = claude.RestoreSignatureIDs(info, jsonData)
```

**这一处偏离了初版设计**。原计划改 `adaptor.go` 的 `ConvertClaudeRequest`，直接在已解析的结构体上改。实际行不通：

- `ClaudeMessage.Content` 是 `any`，反序列化后是 `[]any` + `map[string]any`，改它要逐个类型断言
- `ParseContent()` 返回的是**副本**，改了根本不生效

改成在 `jsonData []byte` 上操作后，与去程的 gjson/sjson 风格完全对称，也不依赖具体内容形态。

### 前端

- `channel-mutate-drawer.tsx`：字段清单加 `scramble_claude_signature_id`，照 `normalize_claude_headers` 补一个 `FormField` 开关
- `channel-form.ts`：schema、两处默认值、解析、序列化共 5 处
- `en.json` / `zh.json`：开关名称与说明文案

locale 目录有 7 种语言，但 `Normalize Claude *` 这类字符串只有 en 和 zh 有翻译，其余直接回退英文源串——本次按既有惯例只补了这两个。

## 失败语义

设计原则：**宁可不动，也不要下发一个回程还原不了的 nonce**。

| 场景 | 行为 |
|---|---|
| base64 解码失败 / 定位失败 / `crypto/rand` 失败 | 原样下发原始签名 |
| Redis 写失败 | 原样下发原始签名（新 UUID 没有记录，回程必然 miss） |
| 回程查表 miss | 原样透传，兼容开关上线前的历史对话和客户端缓存 |
| 回程 MGET 失败 | 整批原样透传 |
| `RedisEnabled == false` | 功能整体不生效，gate 直接短路 |

## 测试

按项目约定扩展 `relay/channel/claude/claude_normalize_test.go`，没有新建文件。14 个用例，覆盖：

- 定位：正确 offset、无 field 11、长度不符、形状不符
- 形状校验：版本位、变体位、连字符位置、大小写
- 生成：200 次无重复且全部合法
- 覆盖：长度不变、原地重定位一致、越界保护
- 不可改写输入：空串、非 base64、无 f11
- 写失败：保持原样且不产生 Redis 写入
- 往返：非流式、流式、多条 thinking 块
- 降级：映射 miss、MGET 失败
- 异常输入：非法 JSON、`content` 为字符串、签名非法 base64

结果：

```
ok  github.com/QuantumNous/new-api/relay/channel/claude
ok  github.com/QuantumNous/new-api/common
ok  github.com/QuantumNous/new-api/common/limiter
```

`go build ./common/... ./relay/...` 与 `relaykit` 独立构建均通过。

开发中修掉了一个**测试自身**的错误：`TestRestoreSignatureIDs_MultipleBlocks` 一开始把还原后的 base64 签名与裸 UUID 比较，实际还原结果是对的。

## 已知边界

| 边界 | 影响 |
|---|---|
| 新格式模型（`claude-sonnet-5-5` 等）header 仅 16 字节，无 `f11` | 该档模型得不到保护 |
| `redacted_thinking.data` 未处理 | 只保护 `thinking.signature` |
| Redis 键过期或丢失 | 该对话后续请求回传时无法还原，上游 400；miss 时原样透传，不会主动改坏 |
| `PassThroughBodyEnabled` 渠道 | 回程不发还原调用，scrambled nonce 原样送到上游会 400 |
| Redis 不可用 | 写失败即不下发新 UUID，行为退化为不处理 |

## 运维注意事项

1. **必须与普通缓存隔离**——独立实例，或 `REDIS_CONN_STRING` 用独立 DB 序号
2. **`maxmemory-policy` 不能与普通缓存共用 `allkeys-lru`**，否则映射键会被静默回收，对应会话直接 400 且无任何告警
3. `REDIS_POOL_SIZE` 默认 10（`common/redis.go:39`），高并发场景需要评估
4. 回程是一次 MGET 批量读、去程是一次同步 SET，相对 LLM 本身的数百毫秒到数十秒可以忽略

## 待决策

1. **TTL 默认 7 天**是否够用。长会话挂更久的话，超过窗口回传会 miss，可用 `CLAUDE_SIGID_TTL_HOURS` 调
2. **`PassThroughBodyEnabled` 与开关同时开启**目前是允许的，但这个组合下回程不做还原、必然 400。是保存时报错拦住，还是允许并记日志？

## 交付信息

| 项 | 值 |
|---|---|
| 分支 | `feat/claude-sig-id-scramble`（已推送 origin） |
| 提交 | `57f74e844` |
| 建 PR | https://github.com/Wxrjiayou/new-api/pull/new/feat/claude-sig-id-scramble |

分析过程中用的三个探针脚本（`claude_sig_probe.py` / `claude_sig_mutate.py` / `claude_sig_parse.py`）硬编码了测试渠道的 API key，**未提交**，仍留在工作区。建议加进 `.gitignore` 或移出仓库。
