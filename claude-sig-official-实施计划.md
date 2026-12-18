# 官转签名开关(official_claude_signature)实施计划

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 在 AWSB 签名开关之外新增官转(first-party)形态的思考签名签发开关,复用签发-存储-还原链路,仅头部形态不同。

**Architecture:** 现有 `claude_sig_awsb.go` 的签发器按 `bedrockModelTable` 整条重建签名并写入 Redis(sha256(B)→A),请求路径按 B 哈希还原——还原与形态无关,零改动。新增 `claude_sig_official.go` 实现官转头构造,`issueClaudeSignature` 等入口增加 profile 参数分发;开关 `official_claude_signature` 与 preserve/passthrough/awsb 互斥,校验在 `model/channel.go`。

**Tech Stack:** Go 1.26(root)+ relaykit DTO,GORM 无涉及;React 19 + i18next 前端开关。

**Spec:** 会话内确认的需求:官转头形态=图片样本(f1=36、无 f2、f11=UUID v4、f19 容器放模型名、无 f14/f15/f17/f22/f24/f27);f11 现场随机生成(沿用现签发逻辑,格式从 12 位数字改为 UUID)。

## Global Constraints

- 工作目录:`d:\New-dev\new-api\.worktrees\official-sig`(分支 `feat/dev-official-sig`,基于 `feat/dev-awsb@1b08af2c0`)
- 官转头字段按升序输出:f1=36, f3=2, f5(可缺), f6, f7, f8="thinking", f11(UUID), f19{f1=模型名}, f21=Unix 秒;**不输出** f2、f14、f15、f17、f22、f24、f27;外层**不输出** f1,输出 f2 + f3=1
- f11 每次签发现场生成 UUID v4(crypto/rand,置版本/变体位,小写 8-4-4-4-12)
- 头部 f5 从原签头部复制(样本无官转 f5 常量,原签缺失 f5 则同样缺省)——实现者的决定,计划代定
- f19.f1 与 f6 同值,均取 `bedrockModelTable[headerF6].wireF6`;f7 沿用表内 `headerF7`——同上,代定
- 主体仍为随机 12/12/48 字节 + 原始 payloadLen 的随机 f5;Redis key 前缀沿用 `claude:sigawsb:`(还原按 B 哈希,与 profile 无关,请求路径零改动)
- 新 Go 代码遵循 AGENTS.md Modern Go 条款;JSON 走 `common.*`;改动的 Go 文件过 gofmt;relaykit 改动需 `GOWORK=off go build ./...` 独立验证
- 测试用 testify(require/assert),扩展既有测试文件,不新建测试文件
- 前端沿用 awsb 开关(44cbdb694)的全部挂点;7 个 locale 文件都加键

## Review Focus

1. 原签有 f6 但头部无 f5 的输入 → 官转签发应输出无 f5 的头(而不是崩溃或塞零)。测试:构造该输入,断言输出头无 f5。
2. 表外模型名(如新模型)→ 官转开关下原样透传,不签发。测试:unknown-model 子测试。
3. 官转与 AWSB 同时开启 → 保存被拒;若存量数据两者皆真,响应路径 official 优先(代码注释固定)。测试:ValidateSettings 表行。
4. Redis 写失败 → 官转签发回退原签,客户端永远拿不到无法还原的 B。测试:failing-store 子测试。
5. 官转签发的 B 在未开启开关的渠道回传 → 还原不受开关门控,正常还原。测试:round-trip 已覆盖(还原函数本就无门控,测试断言其跨 profile 生效)。

---

### Task 1: 后端开关与互斥校验

**Files:**
- Modify: `relaykit/dto/channel_settings.go`(在 `AWSBClaudeSignature` 后加字段)
- Modify: `model/channel.go:1174-1179` 附近(`ValidateSettings`)
- Test: `model/channel_settings_test.go`(扩展既有表)

**Interfaces:**
- Produces: `dto.ChannelSettings.OfficialClaudeSignature bool`,JSON 键 `official_claude_signature`

- [ ] **Step 1: 写失败测试** — `channel_settings_test.go` 表新增 4 行:`official+preserve` 拒绝(wantErr 含 `preserve_claude_signature`)、`official+passthrough` 拒绝、`official+awsb` 拒绝(wantErr 含 `awsb_claude_signature`)、`official` 单开合法
- [ ] **Step 2: 跑测试确认失败** — `go test ./model/ -run TestChannelValidateSettings -v`,预期 FAIL
- [ ] **Step 3: 实现** — DTO 加 `OfficialClaudeSignature bool \`json:"official_claude_signature,omitempty"\``(注释比照 AWSB 字段说明官转形态与互斥);`ValidateSettings` 在 AWSB 两条之后加三条互斥检查,错误文案与既有风格一致(`official_claude_signature cannot be combined with ...`)
- [ ] **Step 4: 跑测试通过** — 同 Step 2 命令,PASS;另 `cd relaykit && GOWORK=off go build ./...` 验证模块独立
- [ ] **Step 5: Commit** — `feat(settings): add official_claude_signature channel option with exclusivity rules`

### Task 2: 官转签发器与 profile 分发

**Files:**
- Create: `relay/channel/claude/claude_sig_official.go`
- Modify: `relay/channel/claude/claude_sig_awsb.go`(signatureParts 加 f5 捕获、入口函数加 profile 参数)
- Test: `relay/channel/claude/claude_normalize_test.go`(扩展既有文件)

**Interfaces:**
- Consumes: Task 1 的 `OfficialClaudeSignature`
- Produces:
  - `type sigProfile int`;`sigProfileNone/sigProfileAWSB/sigProfileOfficial`
  - `func signatureProfile(info *relaycommon.RelayInfo) sigProfile`(替代 `shouldAlignClaudeSignature`;official 优先于 awsb,注释说明存量数据下 official 胜出)
  - `func issueClaudeSignature(sig string, now time.Time, profile sigProfile) string`
  - `func issueClaudeBodySignatures(data []byte, now time.Time, profile sigProfile) []byte`
  - `func issueClaudeStreamSignature(data string, now time.Time, profile sigProfile) string`
  - `func issueOfficialSignature(sig string, now time.Time) (string, bool)`(包内)
  - `parseSignatureParts` 捕获头部 f5:`signatureParts.headerF5 []byte`、`headerF5Seen bool`(AWSB 路径行为不变)

- [ ] **Step 1: 写失败测试** — `claude_normalize_test.go` 新增 `TestOfficialClaudeSignatureIssueAndRestore`:表驱动复用三个既有 fixture(sonnet-4-6/opus-4-7/opus-5);对每个签发(sigProfileOfficial)后解码断言:外层无 f1、f3=1;头 f1=36、无 f2、f3=2、f5 与原签头部 f5 字节相同、f6=wireF6、f7=表值、f8="thinking"、f11 匹配 UUID v4 正则(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)、f19 容器内 f1=f6 同值、f21=now、无 f14/f15/f17/f22/f24/f27;主体 f2/f3/f4/f5 长度与原签一致;`RestoreAWSClaudeSignatureIDs` 逐字节还原原签。另加两个子测试:头部无 f5 的可解析输入 → 输出头无 f5 且仍签发;unknown-model → 原样透传;failing-store → 返回原签
- [ ] **Step 2: 跑测试确认失败** — `go test ./relay/channel/claude/ -run TestOfficialClaudeSignature -v`,预期编译失败(函数未定义)
- [ ] **Step 3: 实现** —
  - `claude_sig_official.go`:`sigProfile` 及常量、`signatureProfile`(nil/未开 Redis → none;OfficialClaudeSignature → official;AWSBClaudeSignature → awsb)、`newSignatureUUID`(crypto/rand 16 字节,b[6] 置 0x40 版本位、b[8] 置 0x80 变体位,hex 小写 8-4-4-4-12)、`buildOfficialHeader(entry, headerF5, hasF5, now)`、`issueOfficialSignature`(解析→查表→官转头→随机主体→无外层 f1)
  - `claude_sig_awsb.go`:`parseHeader` 增加 f5 捕获;三个入口函数加 `profile sigProfile` 参数,`issueClaudeSignature` 内按 profile 分发到 `issueSignature`/`issueOfficialSignature`,存储与失败语义共用;`shouldAlignClaudeSignature` 删除,由 `signatureProfile` 取代
  - 更新既有测试对旧签名的调用点(传 `sigProfileAWSB`)
- [ ] **Step 4: 跑全部 claude 包测试** — `go test ./relay/channel/claude/ -v`,全部 PASS(含既有 AWSB 用例回归)
- [ ] **Step 5: Commit** — `feat(claude): issue thinking signatures in the official first-party shape`

### Task 3: 响应路径挂载

**Files:**
- Modify: `relay/channel/claude/relay-claude.go:126-131、424、493-500`(三处挂点)
- Test: `relay/channel/claude/claude_normalize_test.go`(`TestAWSClaudeSignatureHandlerMount` 表加行)

**Interfaces:**
- Consumes: Task 2 的 `signatureProfile`、三参数版签发函数

- [ ] **Step 1: 写失败测试** — `TestAWSClaudeSignatureHandlerMount` 的 setting 表加一行 `{"official on", `{"normalize_claude_body":true,"official_claude_signature":true}`, true}`(断言签发且可还原,复用既有循环)
- [ ] **Step 2: 跑测试确认失败** — `go test ./relay/channel/claude/ -run TestAWSClaudeSignatureHandlerMount -v`,official 行 FAIL(未签发)
- [ ] **Step 3: 实现** — `relay-claude.go` 三处:`shouldNormalizeBody` 的 preserve||awsb 改为 preserve||awsb||official;两处 `if shouldAlignClaudeSignature(info)` 改为 `if profile := signatureProfile(info); profile != sigProfileNone` 并把 profile 传给签发调用;流式、非流式、closeTruncated 共三处
- [ ] **Step 4: 跑测试通过** — `go test ./relay/channel/claude/ ./relay/ -v`,PASS
- [ ] **Step 5: Commit** — `feat(relay): mount official signature issuing on the response path`

### Task 4: 前端开关

**Files:**
- Modify: `web/src/features/channels/components/drawers/channel-mutate-drawer.tsx`(SENSITIVE_FORM_FIELDS + FormField,紧随 awsb 块)
- Modify: `web/src/features/channels/lib/channel-configuration.ts`(fields 列表 + requestProcessing 条件)
- Modify: `web/src/features/channels/lib/channel-form.ts`(schema、两处默认值、解析、buildSettingJSON)
- Modify: 7 个 locale 文件(en/zh/zh-TW/fr/ru/ja/vi)各加 2 键
- Test: `web/src/features/channels/components/__tests__/channel-configuration.test.tsx`

**Interfaces:**
- Consumes: Task 1 的 `official_claude_signature` JSON 键

- [ ] **Step 1: 写失败测试** — 照 awsb 的 `test.each([false, true])` 模式新增一个用例:编辑 type=14 渠道,`awsb_claude_signature: true` 预置,点 official 开关,断言 aria-checked 翻转、awsb 开关保持,保存 payload 中 `official_claude_signature` 正确出现/省略且 `awsb_claude_signature` 为 true
- [ ] **Step 2: 跑测试确认失败** — `cd web && bunx vitest run src/features/channels/components/__tests__/channel-configuration.test.tsx`,预期 FAIL(找不到开关)
- [ ] **Step 3: 实现** — 完全比照 44cbdb694 的挂点;label 键 `Align Claude thinking signatures with the official API`,description 键 `Issues fresh thinking signatures in the official first-party shape and restores the originals on the way back. Requires Redis. Cannot be combined with Preserve Claude thinking signatures, Bedrock signature alignment, or body passthrough.`;zh:`Claude 思考签名对齐官转形态` / `按官方第一方形态重新颁发思考签名,回传时还原为原始值。需要 Redis。不可与「保留 Claude 思考签名」「Bedrock 签名对齐」或请求体透传同时开启。`;其余 5 语言给出对应译文
- [ ] **Step 4: 跑测试通过** — 同 Step 2,PASS;`bun run i18n:sync` 校验无漂移
- [ ] **Step 5: Commit** — `feat(web): expose official_claude_signature channel toggle`

### Task 5: 全量验证

- [ ] **Step 1:** 工作树根 `gofmt -l .` 仅报 0 个已改 Go 文件;`go build ./...` 通过
- [ ] **Step 2:** `go test ./relay/... ./model/ -count=1` 全绿
- [ ] **Step 3:** `cd relaykit && GOWORK=off go build ./... && GOWORK=off go test ./...` 全绿;`cd ../web && bun run test` 全绿
- [ ] **Step 4:** 无未提交改动,分支提交历史 4 个 feat 提交
