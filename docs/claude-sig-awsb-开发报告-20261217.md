# Claude 思考签名自颁发开发报告

2026-12-17 · feat/dev-awsb · 基线 `3d873f8c6` + 本轮 3 个提交 · Windows amd64

## 一句话

新增渠道开关 `awsb_claude_signature`：开启后，网关对每条 thinking 签名**整条重新颁发**——明文头部按 Bedrock 侧观察到的形态组装，密文域用随机字节按原长度填充——并把原始签名存入 Redis，客户端回传颁发签名时逐字节还原后送上游。

## 配置与行为

配置保存在渠道的 setting JSON 中。`awsb_claude_signature: true` 启用。默认关闭，不开启时行为与现状完全一致。

互斥规则（`ValidateSettings` 保存时校验）：

| 组合 | 结果 |
|---|---|
| `awsb_claude_signature` + `preserve_claude_signature` | 拒绝保存（透传与改写下发语义冲突） |
| `awsb_claude_signature` + `pass_through_body_enabled` | 拒绝保存（透传路径无还原钩子，颁发签名回程必 400） |
| 单独开启 | 有效，需 Redis（`RedisEnabled=false` 时功能整体不生效） |

与已落地的 `preserve_claude_signature` 的关系：preserve 承诺字节不动；本功能承诺字节变了但回程可复原。三个开关构成一条语义轴：默认裁剪 → preserve 透传 → awsb 颁发。

## 颁发行为

每条颁发签名全部由网关新生成：

| 部分 | 生成方式 |
|---|---|
| 明文头部 `f2.f1` | 按模型查表组装：f1=20、f2=1、f3=2、f5（64B 模型常量）、f6（Bedrock 内部代号映射）、f7、f8="thinking"、f11（每次随机 12 位数字文本）、f21（当前 Unix 秒）；4-6 系另带 f14/f17/f22，4-7/4-8 系带 f15(uprof_)，opus-5/sonnet-5 再带 f24/f27 |
| `f2.f2` / `f2.f3` / `f2.f4` | 各自随机填充 12/12/48 字节 |
| `f2.f5`（密文主体） | 随机填充，**长度与原签名一致**（保持响应体大小分布） |
| 顶层 `f1` / `f3` | 按模型表（opus-5 输出 f1=2，其余不输出；f3=1） |

关键设计事实：

- **查表键是签名自带的头部 f6**，不是请求模型名。MAX 侧 4.x/5 代签名头部 f6 恒为规范模型名，5.5 系/fable 系签名没有 f6——"有无 f6"天然完成分档，模型映射、改名渠道都不影响判定。表中没有的名字 → 原样透传。
- **上游永远看不到颁发版**。回程还原是整串替换（`claude:sigawsb:<sha256(颁发b64)>` → 原始签名全文），所以 AEAD 密文域不必自洽，下游也无密钥可验。
- **失败即透传**。base64 解码失败、解析失败、模型未映射、Redis 写失败——任何一步不确定都原样下发原始签名。颁发但未存储的签名在多轮回传时必 400，宁可少颁发一次也不冒险。
- **还原不读开关**。回传可能经过未开启本功能的渠道，映射仍然有效；miss（历史会话、TTL 过期）时原样透传，行为退化为功能上线前。

## 模型覆盖

| 模型 | 处理 | f6 映射 |
|---|---|---|
| claude-haiku-4-5 / -20251001 | 颁发 | claude-haiku-4-5-20251001 |
| claude-opus-4-6 | 颁发 | claude-opus-4-6 |
| claude-sonnet-4-6 | 颁发 | claude-sonnet-4-6 |
| claude-opus-4-7 | 颁发 | claude-opus-4-7 |
| claude-opus-4-8 | 颁发 | claude-quince |
| claude-opus-5 | 颁发 | claude-honey |
| claude-sonnet-5 | 颁发 | claude-saffron |
| haiku-5-5 / opus-5-5 / sonnet-5-5 / fable 系 | 透传（18 字节裸头与 Bedrock 侧相同，且无 f6 可查表） | — |

f5/f14 等常量字节来自 22 条真实 Bedrock 响应样本（`awsb-claude-response-signatures.md`），同一模型两轮采样值稳定。

## 实现

- `relaykit/dto/channel_settings.go`：`AWSBClaudeSignature` 布尔字段。
- `model/channel.go`：`ValidateSettings` 两条互斥校验。
- `relay/channel/claude/claude_sig_awsb.go`（新文件）：线格式解析（只提取头部 f6 与 f2.f5 长度）、模型表、颁发函数、存储接缝（`sigAWSBSave`/`sigAWSBLoad` 可替换，测试用内存 map）、`RestoreAWSClaudeSignatureIDs` 入口。
- `common/redis.go`：新增 `RedisMGet`（批量读，缺失键空串占位；与同族一致不检查 `RedisEnabled`，gate 在调用方）。
- `relay/channel/claude/relay-claude.go`：流式 `signature_delta` 事件与非流式 `RelayFormatClaude` 分支挂载颁发；归一化的签名裁剪对开启渠道跳过（`preserve || awsb`）。
- `relay/claude_handler.go`：`requestplugin.Egress` 之后调用 `RestoreAWSClaudeSignatureIDs`。
- 前端：`channel-mutate-drawer.tsx` 新增开关（位于「保留 Claude 思考签名」之后）、`channel-form.ts` 五处接线、`channel-configuration.ts` 配置徽标、七个 locale 全部翻译，并附保存 payload 测试（114 用例全通过）。

## Redis 容量与运维

- 键：`claude:sigawsb:` + 64 字节 sha256；值：原始签名 b64（1~4KB，观测最长 17KB）。
- 单条约 2.6KB。日均 10 万 thinking 块、TTL 7 天约 26GB——建议独立实例或独立 DB 序号；`maxmemory-policy` 不可用 `allkeys-lru`（键被回收 → 对应会话回传 miss → 上游 400 且无告警）。
- TTL 沿用 `CLAUDE_SIGID_TTL_HOURS`（默认 168 小时）。

## 验证记录

| 命令 | 结果 |
|---|---|
| `GOWORK=off go build ./...`（relaykit 目录内） | 通过 |
| `go build ./relay/... ./common/... ./model/...` | 通过 |
| `go test -count=1 ./relay/channel/claude ./common ./model` | 全部 ok |
| `go test ./model -run TestChannelValidateSettings` | ok（含新增互斥用例） |

新增回归用例（`claude_normalize_test.go`，三条 MAX 侧实测 fixture 覆盖三个档位）：

1. 颁发形态逐字段断言：f6 映射、f11 十二位、f21、档位字段存在性（f14/f17/f22 vs f15 vs f15+f24+f27）、外层 f1（opus-5 有、其余无）。
2. 尺寸保持：f2/f3/f4/f5 四段长度与原签名一致。
3. 往返闭环：颁发 → 内存存储 → 还原 → 与原始签名逐字节相等；流式事件与多块（含两档混排）同验。
4. 失败语义：非 base64、截断、未知模型、无 f6 裸头、存储写失败、还原 miss、Redis 关闭。
5. Handler 挂载：开关开/关走 `HandleClaudeResponseData` 全链路，开启时响应已颁发且能还原。

## 未覆盖部分

- 未向真实 MAX 渠道发请求做线上闭环（本地测试全部用捕获的 fixture）。
- 5.5 系透传假设（外层 f1=4 一致性）未用真实 MAX 流量核实；若不一致需在表中加对应条目，表结构已预留。
- `redacted_thinking.data` 不在本功能范围。
- 未做 `bun run i18n:sync` 全量校验（文案按 preserve 键相邻位置手工对齐插入，键名与抽屉内 `t()` 调用逐字一致）。
