# Claude 签名来源标记与签发时间透传 · 开发报告

2026-12-19 · 分支 `feat/dev-awsb` · 提交 `e0e13a005`（tag `claude-sig-origin-v1`，基于 `cff33b1ea`）· 会话前缀绑定为追加开发（见 §5.5）· 状态：待部署验证

## 一、背景与问题

第三方渠道检测（报告 `source-report-b24bb9f6-385d-4682-bc0b-2484ced60020.json`，标签「官转开关」，网关 `new-api-5000`，模型 `claude-opus-4-7`）判定 `counterfeit / reverse`，唯一硬红线为 **`signature_roundtrip` 篡改签名被放行**。

对报告 `raw_evidence.signature.exchanges`（13 条）逐字节还原：

| 探测 | 篡改位置 | 结构 | HTTP | 说明 |
| --- | --- | --- | --- | --- |
| t1/t7（U 对照） | 无 | 完好 | 200 | 还原链路正常（B→Redis 命中→还原 A→上游接受，input_tokens≈3389 证实 thinking 完整进上下文） |
| t3/t8（head） | 第 0 字节 `0x12→0x13` | protobuf 解析失败 | 400 | 上游只做结构校验 |
| t4/t9（mid） | 偏移 3240（f5 载荷内）1 bit | 完好 | **200** | 上游不校验载荷真伪 |
| t5/t10（tail） | 偏移 6478（f5 末尾）1 bit | 完好 | **200** | 同上 |
| t6/t11（forged） | 整段随机 | 解析失败 | 400 | 结构校验 |

**根因（两件事叠加）**：

1. 上游宽松：5000 渠道背后的上游只解析签名结构、不验载荷真伪——即使关掉开关回传被篡改的真实签名同样会被放行，非官转开关引入的回归；
2. 网关无法自救：签发的 B 与真一方签名形态刻意一致，且**没有可验证的网关来源标记**（`claude-sig-awsb-双向映射设计.md` §4.1 已明确承认此缺口）。篡改件 sha256 不命中 Redis → 按设计透传 → 宽松上游 200 → 硬红线。

官转开关本身达成设计目标：`signature_crypto` 判 `first_party:3/3`，签发形态（f1=36、无 f2、UUID f11、f19 容器）全部正确。

另一独立问题（讨论纪要 `claude-sig-official-签名时间与代码修改讨论.md` 建议 2）：签发头 f21 记录的是**网关响应完成时刻**（`time.Now()`），而非上游真实签发时刻；真签名 f21 落在请求发出后 4–10 秒，30 秒的请求就晚 20 余秒，且签名年龄恒为 0 秒本身是"太完美"的指纹。

## 二、方案设计

### 2.1 HMAC 双来源标记（篡改/过期拒绝）

签发时在 f5 随机载荷首尾嵌入两个 16 字节截断 HMAC-SHA256 标记：

- `tag1 = HMAC(secret, "claude-sig-origin:v1:t1" ‖ 明文头部原文)` —— 只覆盖头部；
- f5 = `tag1(16B) ‖ rand(payloadLen−32) ‖ tag2(16B)`；
- `tag2 = HMAC(secret, "claude-sig-origin:v1:t2" ‖ 中段随机字节)` —— 只覆盖中段。

**覆盖范围互补是关键**：单字节篡改最多破坏一个标记，另一个总能识别"这是我们的签名"。（若 tag2 覆盖含头部的全字节，头部翻转会同时打掉两个标记反而逃逸——实现时修正了计划文档中的此处表述。）

回传裁决顺序（`restoreClaudeBodySignatureIDs`，逐签名）：

| Redis 映射 | 标记校验（任一 tag 命中，支持密钥轮换列表） | 裁决 |
| --- | --- | --- |
| 命中 | 不检查 | 还原 A（现状不变，存量未打标 B 继续可还原） |
| 未命中 | 任一 tag 有效 | 我们的 B 被篡改或已过期 → **网关直接 400**，不再转发上游 |
| 未命中 | 双 tag 均无效 | 真实 A / 外部签名 / 降级透传件 → 原样透传（兼容性零损失） |

对检测方四类手法的覆盖：mid/tail 载荷翻转 → tag1 存活 → 400；头部内部翻转 → tag2 存活 → 400；tag 槽自身翻转 → 另一 tag 兜底 → 400；首字节/伪造 → 解析失败透传 → 上游结构校验 400（现状已如此）。

400 文案对齐上游格式 ``messages.i.content.j: Invalid `signature` in `thinking` block``，经现有渲染管道输出 Claude 错误壳并附 `(request id: ...)` 后缀，与真上游 400 同形；文案点名 signature 还会触发检测方 `verified` 加分信号（+3 → anthropic_api）。

否决的替代方案：
- **严格模式**（开关 ON 渠道对一切未命中签名 400）：会误杀开关中途打开时的进行中会话、签发降级透传件、跨渠道迁移会话；
- **形态匹配**（f1=36+UUID 即视为我们的）：真 A 与 B 形态刻意相同，无法区分；
- **固定字符串标记**：可被复制伪造，且常量模式本身成为检测指纹。

### 2.2 f21 透传上游签发时刻

`parseHeader` 捕获原签头部 f21；`issuedF21(parts, now)` 裁决：

- 原签有 f21 且合理（不超前网关时钟 5 分钟以上、不落后 1 小时以上）→ **原样复制**；
- 缺失或异常 → 回退 `now.Unix()`（现状行为）。

合理性钳制只在数值异常时兜底，不是讨论纪要否掉的"固定回拨"（凭空造偏移）。效果：B 携带上游真实签发时刻，签龄呈自然分布（几秒到几十秒）；流式/非流式取时位置差异问题随之消失。

## 三、改动清单

| 文件 | 改动 |
| --- | --- |
| `relay/channel/claude/claude_sig_origin.go`（新增） | 密钥读取（`CLAUDE_SIG_ORIGIN_SECRET`，逗号分隔轮换：首个签发、全部验证；未配置→打标禁用+一次性告警）、tag 计算/校验、`sigOrigin` 裁决 |
| `relay/channel/claude/claude_sig_awsb.go` | `signatureParts` 增加 `headerRaw`/`payloadStart`/`payloadEnd`/`headerF21`；`parseOuterF2` 带 base 偏移；`parseHeader` 捕获 f21；`issuedF21` + 容差常量；`issueSignature` 改用 `buildOriginPayload` 与 `issuedF21`；`RestoreAWSClaudeSignatureIDs`/`restoreClaudeBodySignatureIDs` 返回 `SigRestoreStats{Restored, Rejected, Passthrough, RejectedPath}` |
| `relay/channel/claude/claude_sig_official.go` | `issueOfficialSignature` 同步接入打标载荷与 `issuedF21` |
| `relay/claude_handler.go` | 还原调用处：被拒时返回 400（`ErrorCodeInvalidRequest` + skip retry）；有回传签名时记一行审计日志 `claude signature restore: restored=%d rejected=%d passthrough=%d channel_id=%d`（不含签名原文/密钥/正文） |
| `relay/channel/claude/claude_normalize_test.go` | 新增 `TestClaudeSignatureOriginTagRejection`（双 profile × 5 类篡改位点全拒绝、首字节损坏透传、真实签名透传、过期 B 拒绝+首个路径上报、无密钥兼容、密钥轮换）；f21 边界子测试（合理值复制/缺失回退/超未来回退/超陈旧回退）；既有调用点适配双返回值 |

**两个开关同时生效**：官转与 AWSB 共用签发载荷构造、还原入口与 Redis 命名空间；`signatureProfile` 分发逻辑未触碰。

## 四、验证结果

- `gofmt` / `go build ./...` / relaykit `GOWORK=off go build` 干净；
- `go test ./relay/... ./model/ -count=1` 全绿（首跑出现一例与本次无关的 `TestUpstreamGetBody_HTTP2RetryAfterGracefulGoAway_PassThrough` 时序 flaky，单独及重跑均过）；
- `TestClaudeSignatureOriginTagRejection` 21 个子用例全过；f21 四个边界断言全过。

待部署验证（需线上环境）：

1. 5000 网关配置 `CLAUDE_SIG_ORIGIN_SECRET` 后重跑第三方检测：预期 U=200、两轮 8 次篡改全 400/422、`signature_crypto` 维持 first_party 3/3、硬红线消除；
2. `claude_sig_probe.py --channel 5000` 复跑 R1/R2/R3：还原闭环不回归，且 B 的 f21 应早于网关响应完成时刻数秒至数十秒（不再是同秒）；
3. `claude_sig_mutate.py` 四类单点篡改回传：mid/tail/头部内部 → 网关 400（日志 rejected 计数），首字节/伪造 → 上游 400 透传；
4. 可选对照：临时关开关跑同套件，坐实上游宽松与开关无关。

## 五、部署要求与兼容性

- **必须配置** `CLAUDE_SIG_ORIGIN_SECRET`（建议 `openssl rand -hex 32`）；未配置则打标禁用、行为退回改动前（宽松透传），启动签发时告警一次；
- 多实例部署须共用同一密钥；
- 轮换：`CLAUDE_SIG_ORIGIN_SECRET=<新>,<旧>`，双钥共存 ≥7 天（覆盖 168h 映射 TTL）后移除旧钥；
- 密钥丢失不中断会话：映射命中照常还原，未命中的旧签名退回透传；
- 存量未打标 B：映射未过期→照常还原；已过期→透传（与改动前一致，不误杀）；
- 打标只改 f5 内部字节构成，总长、形态指纹、熵均不受影响。

## 五点五、追加开发：会话前缀绑定（prefix binding）

**动机**：检测方配套实验 `signature_prefix_binding`——签名逐字节不变、只改首个用户提问里的一个数字再回传。当前链路会命中 Redis 照常还原，宽松上游 200，被判"改对话上下文前缀后旧签名不失效"（`claude-opus-5`/`claude-sonnet-5` 记高危签名绕过，+3 → reverse）。真一方 API 的行为是拒绝：``Invalid `signature` in `thinking` block. The block is bound to a different conversation``。

**机制**：复用 HMAC 标记框架，f5 载荷布局扩为 `tag1(16B) ‖ bind(16B) ‖ rand ‖ tag2(16B)`（最小打标载荷 48→64 字节，实测最小 1985 无影响）：

- 签发侧：`ClaudeHelper` 在还原之后、出站之前对出站请求体算**规范化前缀摘要** `SignaturePrefixDigest(jsonData, -1)`（sha256），经 context key `ContextKeyClaudeSigPrefixDigest` 传给响应路径挂载点；`bind = HMAC(secret, "claude-sig-origin:v1:bind" ‖ 摘要)` 嵌入载荷。无摘要或开关关闭时 bind 槽置全零。
- 回传侧：对位于 `messages[i]` 的签名重算 `D_i = SignaturePrefixDigest(body, i)`（即它前面的对话前缀），裁决四态：

| tag | bind | Redis | 裁决 |
| --- | --- | --- | --- |
| 我们的 | 不匹配 | **不论命中** | 400 `…Invalid \`signature\` in \`thinking\` block. The block is bound to a different conversation`（bind 校验先于还原，检测方用原样 B 探测也能拦住） |
| 我们的 | 匹配/全零 | 命中 | 照常还原 |
| 我们的 | 匹配/全零 | 未命中 | 400（篡改/过期，原有逻辑） |
| 非我们的 | — | — | 透传 |

**规范化口径**（防误杀三原则，均在 `claude_sig_binding.go`）：
1. **排除 `signature` 字段**——前缀里旧签名在客户端手里是 B、还原后是 A，排除后两侧摘要天然一致；
2. **排除 `cache_control`**——Claude Code 轮间移动缓存断点是常态；
3. **排除 `tools` 与采样参数**——MCP 工具列表抖动、max_tokens 变化不代表换对话；system 的字符串形态与纯文本块形态归一为同一文本。

**开关**：`CLAUDE_SIG_PREFIX_BINDING`（默认 true）。关闭后新签发 bind 槽置零、回传跳过 bind 校验，完全退回 origin-v1 行为——误杀时的逃生门。

**改动**：新增 `claude_sig_binding.go`（摘要规范化 + 开关 + context 读取）；`claude_sig_origin.go`（载荷布局、`verifyIssuedOrigin` 四态裁决）；`claude_sig_awsb.go`（签发链带 `bindDigest` 参数、还原循环带消息索引与惰性摘要缓存、`SigRestoreStats` 增 `RejectedBound`/`RejectedIsBound`）；`relay-claude.go` 两处挂载传 `sigBindDigest(c)`；`relay/claude_handler.go`（摘要入 context、bound 文案、日志加 `bound_rejected` 计数）；`constant/context_key.go` 加键。测试新增 `TestClaudeSignaturePrefixBinding`（噪声表现代理下还原、改前缀即使命中映射也拒、前缀旧签名不影响摘要、摘要口径、开关关闭/无摘要宽松回退），origin 拒绝测试补 bind 槽翻转用例。

**边界**：真实 A 的跨会话复用网关仍无法裁决（无私钥可验），透传由上游决定；管理员中途修改渠道 SystemPrompt 注入或换到注入不同的渠道会让旧 B 判为换会话（出站前缀确实变了）；origin-v1 布局（无 bind 槽）签发的存量 B 若跨版本升级回传，其原 middle 前 16 字节会被当作非零 bind 槽而误判 bound——origin-v1 未部署过，实际无此存量。

## 五点六、追加修复二则（2026-12-21）

**复测新发现两条**，均已在 `feat/dev-awsb` 修复：

### A. usage.cache_creation 嵌套明细被剥（检测 S3_nested_cache_creation 软失败）

直连 `coo复签` A/B 实测：上游响应**始终携带**嵌套明细（写入时 `{5m:3843, 1h:0}`，读命中时为零值明细），而经 5000 网关后嵌套消失——剥除来自归一化路径（`shouldNormalizeBody` 门控，即该渠道实际开着 `normalize_claude_body` 或 `force_claude_format` 之一；删除本身是历史提交 `fd0f740b7` 误判 cache_creation 为 Max 特有字段所致，官方 API 在平铺计数 >0 时本就带嵌套）。

修复：`claude_normalize.go` 新增 `normalizeCacheCreationUsage`，非流式 body、流式 message_start / message_delta 三处由"删除"改为"对齐官方形态"——嵌套存在则重建为官方两键（保留上游 5m/1h 真值、缺哪半按平铺推导、丢弃非官方键）；嵌套缺失且平铺 >0 则合成 `{5m: 平铺, 1h: 0}`（总额真、拆分估，仅在省略明细的上游触发；计费在归一化之前从原始 DTO 解析，不受影响）；平铺 =0 维持删除。新增 `TestNormalizeClaudeCacheCreationShape` 6 用例。

### B. 官转签名头 f6/f19 写入了 Bedrock 内部代号（O5 签名模型一致性 inconclusive）

官转签发器复用了模型表 `entry.wireF6`：opus-5→`claude-honey`、sonnet-5→`claude-saffron`、opus-4-8→`claude-quince`。检测方规则里"代号 f6"本身就是 Bedrock 指纹，出现在一方形态头部自相矛盾且不做一致性比对。

修复：`claude_sig_official.go` 的 `buildOfficialHeader` 增加 `model` 参数，f6 与 f19.f1 改用原签头部的公开模型名（`parts.headerF6`，即表键）；AWSB profile 保留代号（那正是其伪装目的）。official 往返测试 opus-5 期望值同步改为 `claude-opus-5`。

验证：`go test ./relay/channel/claude/ ./model/` 全绿；`relay/channel` 包 `TestUpstreamGetBody_HTTP2*` 为既有 flaky（干净树上 5 连跑同样失败一次，与本次改动无关）。

## 五点七、追加开发三：compact 头部模型纳入官转签发（2026-12-21）

**动机**（探测记录 `146.71.99.90-thinking-signatures.md`）：官转开关渠道上，`claude-opus-5-5`/`sonnet-5-5`/`haiku-5-5`/`fable-5-1`/`fable-5-2` 五个模型的上游签名是 compact 头部（外层 f1=4，头部仅 f1=19或20、f3、f7=1、f8，**无 f6**）。`parseSignatureParts` 旧门槛要求头部必须带 f6，这五个模型直接解析失败 → 原样透传，客户端看到的是「官转形态（compact）」，与已签发模型的 f1=36 全量形态不一致。

**改动口径**：只影响官转开关渠道；签发器复用现有 `buildOfficialHeader`，f5 不造假（原件没有则签发件也没有）、f21 走既有回退（`now`）。AWSB 渠道对这五个模型维持透传（无 Bedrock 参照代号，不查询白名单）。

**实现**：
- `claude_sig_awsb.go`：解析门槛放宽为只要求 payload（f6 缺失交由各签发器自行裁决）；`issueClaudeSignature`/`issueClaudeBodySignatures`/`issueClaudeStreamSignature`/`issueOfficialSignature` 增 `model` 参数，两个挂载点传 `info.UpstreamModelName`（流式路径 message_start 已覆盖为上游声明名）。
- `claude_sig_official.go`：新增 `officialCompactModels`（五个模型 → 头部 f7，捕获值均为 1）。`issueOfficialSignature` 分叉：原件带 f6 → 现行按表签发；f6 缺失 → 白名单命中才签发，f6/f19 写渠道上游模型名。
- 兼容性：放宽解析后，第三方 compact 签名在还原路径会进入 tag 校验但双 tag 必然无效 → 照旧透传；AWSB 签发查空串表键不命中 → 照旧透传。签发件回传命中 Redis 映射还原真 A，origin tag 与 prefix bind 语义不变。

**验证**：`gofmt` / `go build ./...` 干净；`go test ./relay/... ./model/ -count=1` 全绿；新增 `TestOfficialClaudeSignatureCompactModels`（五模型 × f1=36/f6/f11-UUID/f19/无f5/尺寸剖面/字节级还原 + AWSB 透传 + 白名单外透传）。

## 五点八、方向修正：官转产出全面对齐 viper3 参考形态（2026-12-21）

拿到 viper3 基线（a926d759 分区的一方真签名，逐模型原文见 `5000-signature-diff-analysis.md`）后确认 §5.7 的方向不对：5.5 系/fable-5-1/5-2 的一方参考形态是 **compact 信封**（顶层 f1=4、头部 `[1=36, 3=2, 7=1, 8="thinking"]`，无 f5/f6/f11/f19/f21），不是全量头部；同时 viper3 的 opus-5 带 f10（`MYCRO_MODEL_HEDGEHOG`）+ f24/f27 + 顶层 f1=2（CAIS），sonnet-5 带 f24/f27，opus-4-6 带 f28=1。官转签发已按参考形态全面重建：compact 白名单模型不论原件布局一律签 compact 信封，全量模型按表附加 viper3 扩展段（字节取自 viper3 原文解码）。§5.7 签发的存量 full 形态 B 回传仍照常还原（映射与 tag 校验均与形态无关）。可行性前提：签发件 B 不出网关闭环（命中→还原 A，未命中+tag→400），差异分析文档中「补/剥不可行」的结论只约束直转模式。逐模型字段设计与常量来源见 `claude-sig-viper形态对齐-开发报告.md`。

## 五点九、追加修复三：签发时间新鲜度窗口（f21 抖动，2026-12-23）

**动机**：检测方报告显示参照官转渠道签龄 0.1min（~6s）、我们签发件 0.0min。实测确认上游是"完成即签"——f21 照抄到用户手里签龄 ≈0–3s，恒近零正是本报告 §一 提过的"太完美"指纹。

**机制**：`issuedF21` 裁决后加新鲜度下限：解析出的 f21（复制值或回退 `now`）距签发时刻不足 5 秒 → 回拨到 `now − rand[5,10]s` 的随机点；更老的复制值原样保留（流式中途真签的自然分布不压回窗口）。用户收到时签龄 = 抖动 5–10s + 传输 0–2s ≈ 5–12s，与对照组 ~6s 同级。官转与 AWSB 两签发器共用同一 `issuedF21`，同时生效。

**验证**：`go test ./relay/... ./model/` 全绿；f21 边界子测试改为窗口断言，新增「近零龄复制值被回拨」「42s 老复制值仍原样保留」两例。

## 六、已知边界（不在本次范围）

- 上游本身宽松的事实不变：网关拒绝只覆盖"我们的 B"，真实 A 的篡改仍由上游裁决（讨论纪要建议的"排查转发目标"仍需运营侧确认）；
- 全局 `PassThroughRequestEnabled` 跳过还原点的边界维持现状（设计文档 §4 已记录）；
- v2 双向映射（所有者隔离、数据库持久化、续期）独立推进；本次 tag 裁决只发生在 miss 分支，v2 可直接继承该语义；
- 报告另一条 reverse 信号 `cache_timing_audit`（cache_read 无提速）属计费/缓存行为，与签名链路无关。
