# Claude message_id 官方形态重写 · 开发说明

2026-12-21 · 分支 `feat/dev-awsb` · 提交 `02fe8f965`（后端）+ `ed9bb488b`（前端开关）· 状态：已推送，待部署验证

## 一、背景与动机

第三方检测与我们的对照采样发现：真官转渠道与部分中转渠道的 **message_id 结构存在可检出差异**。

| 渠道 | 样本 | message_id 形态 |
| --- | --- | --- |
| viper3.ai（真官转） | 12-19 同日 15 模型 | `msg_011CiBB…`×14 + `msg_011CiBA…`×1 —— 前缀 8~9 位恒定，仅尾部随机 |
| kkhub（同事实测，自称"也是改的"） | 12-20/21 连测 | `msg_011CiEB2oyn5…` / `msg_011CiEB2xfRD…` / `msg_011CiFA…` —— 共享前缀更长（12 位），整体比 viper3 更晚 |
| coo复签（我们的上游） | 12-18 实测 7 条 | `msg_01T58Y…` / `msg_013dJd…` / `msg_01euZp…` —— 首字符大小写数字均匀散布，**零时间结构** |

**结论**：官方 message_id 是**时间可排序**的 base62 标识（KSUID/UUIDv7 设计家族，见调研文档 `claude-官转id-调研.md`）：`msg_01` + 缓慢递增的时间高位 + 随机尾部。同行中转（kkhub）已经学会仿写，coo复签仍是纯随机——任何做"多条 id 前缀一致性/时序单调性"分析的检测都会把我们的渠道标出来。

补充事实（决定了改造零风险）：**message_id 不会回传上游**——Claude Messages API 的输入规范只接受 `role` + `content`，`id` 是纯响应侧字段；不参与签名验证、不影响计费、不参与缓存键。网关重写它是完全本地的行为。

## 二、编码设计

### 2.1 结构

```
msg_01 + base62(时间量, 定宽5字符) + base62(随机, 17字符)      总长 28
```

### 2.2 时间量标定

官方精确公式未公开，我们无法也不需要复刻位级结构——**只需满足对外可观测的不变量**。从实测数据标定两个参数：

| 参数 | 值 | 来源 |
| --- | --- | --- |
| 锚点时间 | 2026-12-19T13:40:00Z（Unix 1797687600） | viper3 采样窗口 |
| 锚点值 | 17806101 = base62 `"1CiBB"` | viper3 前缀反解（字母表 `0-9A-Za-z`） |
| 速率 | 670 秒 / 单位 | viper3(12-19)→kkhub(12-20/21) 漂移 +186 单位 ≈ 123600s，拟合 665±10%，取整 670 |

```
v(t) = 17806101 + floor((t − 1797687600) / 670)      (t < 锚点时钳到锚值，防时钟回拨逆序)
```

按此模型，逐位进位周期 ≈ c5:11min、c4:11.5h、c3:30 天——与 viper3（10 分钟内跨一次 c5）和 kkhub（连测共享到 c6）的观察吻合。

### 2.3 满足的可观测不变量（检测方可验证的全部性质）

1. 长度 28、字符集 `msg_01` + base62 ✓
2. 同一时间窗口内前缀恒定（viper3/kkhub 同现象）✓
3. 跨窗口字典序单调递增 = 创建时序 ✓
4. 随机尾 ~101 bit 熵，唯一性与外观俱备 ✓
5. 生成的前缀落在**当前**真实窗口（`1CiE/1CiF` 附近，而非过期的 `1CiBB`）✓

### 2.4 否决的替代方案

- **透传上游不动**：coo复签的随机 id 是持续暴露面，且同行已在仿写，检测门槛只会更低。
- **复刻精确 KSUID**：官方 epoch/位布局不可知，追求位级一致是浪费——所有外部校验都止步于上述不变量。
- **跟随归一化开关**：用户明确要求独立开关；且该功能与签名、body 归一化解耦，单独启停便于灰度。

## 三、实现清单

### 3.1 后端（`02fe8f965`，4 文件 +112）

| 文件 | 改动 |
| --- | --- |
| `relaykit/dto/channel_settings.go` | 新增 `OfficialClaudeMessageID bool`，JSON 键 `official_claude_message_id`，无互斥校验（特性独立） |
| `relay/channel/claude/claude_normalize.go` | `generateClaudeMessageId(now)`：锚点常量（`messageIDRefUnix/RefValue/UnitSecs/RandLen`）+ 定宽 base62 时间段 + `randBase62(17)` 随机尾；复用既有 `encodeUint64Base62`/`randBase62` |
| `relay/channel/claude/relay-claude.go` | 两处挂载，均带 `info.ChannelMeta != nil` 守卫（`ChannelSetting` 是指针提升字段，nil meta 的老测试夹具会 panic——实测发现并修复）：<br>① 非流式 `HandleClaudeResponseData`：`setBytes(responseData, "id", …)`（在 stripReqID 后、签发链前）<br>② 流式 `HandleStreamResponseData`：仅 `message_start` 事件 `setStr(data, "message.id", …)` |
| `relay/channel/claude/claude_normalize_test.go` | `TestOfficialClaudeMessageIDRewrite`：生成器形状/窗口前缀/单调/回拨钳制 + 非流式开/关 + 流式开/关（共 6 断言组，全绿） |

生效条件：**只受自身开关控制**，与 `normalize_claude_body`/`force_claude_format`/签名开关无耦合。流式只在 message_start 重写一次，其余事件不携带 id。

### 3.2 前端（`ed9bb488b`，10 文件 +48）

完全比照 `official_claude_signature` 的挂点模式：

- `channel-mutate-drawer.tsx`：SENSITIVE_FORM_FIELDS + "请求处理"分区 FormField（位于"对齐官转形态"之后），沿用 `sensitiveLocked` 禁用语义
- `channel-form.ts`：zod schema、两处默认值、settings 解析（`=== true`）、buildSettingJSON（仅 type 14 序列化）
- `channel-configuration.ts`：fields 列表 + 请求处理徽标条件
- 7 个 locale 各加 label/description 键
- 按指示未跑前端测试/typecheck；locale JSON 有效性已程序校验

### 3.3 开关汇总

| 项 | 值 |
| --- | --- |
| 渠道设置键 | `official_claude_message_id`（settings JSON 直接开：`{"official_claude_message_id":true}`） |
| 前端 | 渠道抽屉"请求处理"分区："按官方形态重写 Claude 消息 ID"（需重新构建前端后可见） |
| 门控 | 仅 Anthropic 型渠道（type 14）序列化；响应格式为 Claude 原格式时生效 |

## 四、验证与部署

1. `gofmt` / `go build ./...` / relaykit `GOWORK=off go build` / `go test ./relay/... ./model/` 全绿。
2. 部署后冒烟：开启开关跑一次非流式 + 一次流式，响应 `id` 与 `message_start.message.id` 应匹配 `^msg_01[0-9A-Za-z]{22}$`，且同一分钟内的多条 id 前缀一致；连发多条按时间字典序递增。
3. 第三方复检：采样渠道 id，验证"同时段共同前缀 + 跨时段递增"两项结构特征与真官转同构。
4. 若后续取得 kkhub 测试的精确时刻或新一批真官转样本，可回改 `messageIDUnitSecs`（670）与锚点，代码单点可调。

## 五、已知边界

- 时间速率 ±10% 拟合误差：只影响"第 5-6 位换窗的相位"与真实官方不同步，不影响任何可观测不变量。
- 若官方未来改版 id 结构（长度/前缀族），此处常量需跟进——文档与 `claude-官转id-调研.md` 是校准依据。
- `x-request-id` 响应头透传问题与本特性无关，另见分支讨论（尚未在两分支上屏蔽）。
- 未提交：本说明文档、message_id 功能相关的全部代码已随两个提交推送。
