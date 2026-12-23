# AWSB / lyy 渠道 thinking 签名与响应头行为对照报告

- 日期：2026-12-23
- 工具：`签名探测工具以及报告/claude_sig_probe.py`（三次请求法：R1 新对话 / R2 同对话回传续聊 / R3 新对话同 prompt，另加 `--extra 2` 共 5 条签名）
- 模型：两渠道均为 `claude-sonnet-5-5`
- 数据目录：
  - `sig-probe-awsb-hdr-20261223/awsb/`（当日 19:44 采集，R1 即命中 thinking）
  - `sig-probe-lyy-hdr-20261223/lyy/`（当日 22:44 UTC+8 晚间采集；日志 `sig-probe-lyy-adaptive-20261223.log`）

## 一、摘要

| 维度 | awsb（awsbedrockapi.com） | lyy（api.lyyueqian.tech） |
|---|---|---|
| 上游形态 | Bedrock 透传（`msg_bdrk_*`） | Bedrock 透传（`msg_bdrk_*`） |
| 签名结构 | 官转原生形：无明文模型名 / 无 nonce UUID / 无签发时间 | 同左，封套逐字段一致 |
| `thinking.enabled` | **接受**，直接 200 | **拒绝**，400 并提示改用 adaptive |
| `thinking.adaptive` | 未测（本轮用 enabled） | 接受；hard 题不触发思考，xhard 题触发 |
| 响应头数量 | 8 个（极简） | 成功 18 个 / 错误 7 个 |
| 网关版本串 | `v1.0.0-rc.52` | 成功 `v1.0.0-rc.51`、**报错 `restore-close-gates-20261125`** |
| R2 同对话续聊 | 200，签名可回传 | 200，签名可回传 |
| 5 条签名去重 | 全唯一，无复用 | 全唯一，无复用 |

结论先行：**两个渠道的签名是同一种东西**——Bedrock 官方原生形态的 AEAD 密文封套，网关侧没有做任何签名改写或字段剥离。两者的差异全部在**传输层（响应头、代理链）与参数策略（thinking 字段过滤）**上。

## 二、探测过程记录

### awsb（本轮之前已完成）

- `--thinking-type enabled --thinking-budget 1024 --extra 2`，tier=hard 一发命中 thinking（R1 thinking_tokens=993）。
- R1/R3/extra 均为 `stop_reason=max_tokens`（max_tokens=2048 被思考吃满），R2 续聊为 `end_turn`。

### lyy（本轮新采集，两次尝试）

1. **第一次（enabled 模式）全灭**：R1 在 120s、300s 超时下均 read timeout；R3 起拿到 400：
   > `"thinking.enabled" is not supported for this model. Use "thinking.adaptive" and "output_config.effort" to control thinking behavior.`
   额外样本同样 400。即 **lyy 网关对 thinking 参数做了白名单过滤**，enabled 直接打回。
2. **第二次（adaptive + require-thinking）成功**：tier=hard 返回 200 但 `thinking_tokens=0`（adaptive 下模型自判不思考），升级 xhard 后命中（R1 thinking_tokens=1019）。
3. 连通性背景：lyy TLS 握手实测 ~10s（RRT ~240ms），根路径 20s 无响应；首轮 120s 超时与此弱链路特征一致，不是签名/网关逻辑问题。

## 三、响应头对照

### awsb 成功响应（固定 8 个）

```
alt-svc / connection(close) / content-length / content-type(application/json)
date / x-amzn-requestid / x-new-api-version: v1.0.0-rc.52 / x-oneapi-request-id
```

### lyy 成功响应（18 个）

awsb 的 8 个之外，多出：

```
cache-control: no-store
referrer-policy: strict-origin-when-cross-origin
server: nginx
set-cookie: SERVERID=…|…   ← 负载会话粘滞；R3 换到了另一个后端（值不同）
vary: Accept-Encoding
via: 1.1 Caddy              ← 多一层 Caddy 反代
x-content-type-options: nosniff
x-frame-options: DENY
x-request-id: <uuid>        ← 与 x-amzn-requestid 不同的自建请求号
x-shep-deployment: v0230-shep32-g67   ← 部署标识，awsb 无
```

### lyy 错误响应（400，仅 7 个）

```
connection / content-length / content-type(application/json; charset=utf-8)
date / server: nginx / x-new-api-version: restore-close-gates-20261125 / x-oneapi-request-id
```

三个值得注意的点：

1. **400 由网关本地产生**：没有 `x-amzn-requestid`（未触达上游），也丢掉了成功路径的整层安全头——安全头是后段（Caddy/nginx 成功分支）加的，不是全链路统一加。
2. **版本串不一致**：成功路径 `v1.0.0-rc.51`，错误路径 `restore-close-gates-20261125`——说明该实例是自建分支（feature 分支命名进了版本号），且版本串来源不止一处（一处硬编码或注入差异）。做渠道指纹识别时这是个高辨识特征。
3. **content-type 差异**：awsb `application/json`（透传上游原值），lyy `application/json; charset=utf-8`（网关重写；成功响应同样带 charset，说明这一处是网关统一行为而非仅错误分支——lyy 连 200 的 content-type 也带 charset）。

## 四、签名结构对照

### 封套（两渠道完全同形）

```
f1        varint 4                     ← 固定
f2        msg                          ← 签名主体
  f1      msg{f1=36, f2=1, f3=2, f7=1, f8="thinking"}   ← 块类型标签，固定
  f2      bytes(12)                    ← 每次不同（lyy 有两条被走查器试解析成 msg(12)，见下）
  f3      bytes(12)                    ← 每次不同
  f4      bytes(48)                    ← 每次不同
  f5      bytes(≈密文,随思考长度变化)    ← 每次不同
f3        varint 1                     ← 固定
```

熵 7.76–7.94 bits/byte，全高熵密文；三条请求逐字段判定：

- **固定（7 项）**：`f1`、`f2.f1.*` 全部、`f3`
- **每次不同（3 项）**：`f2.f3`、`f2.f4`、`f2.f5`
- **结构不定（5 项）**：`f2.f2` 及其试解析子字段——**这是走查器的解析歧义，不是真实结构差异**。该字段两渠道实际都是 12 字节随机值；当字节恰好构成"可完整消耗的 protobuf"时 `length_node` 就报成 msg。awsb 三条都碰巧解析为 bytes，lyy 两条解析为 msg。对照时应把 `f2#0>f2#0` 视为与 `f2#0>f3#0` 同类的 12B 随机字段。

### 官转形态判定（对照此前 5000/viper 系列）

| 特征 | 官方/Bedrock 原生 | awsb | lyy |
|---|---|---|---|
| 明文模型名字符串（`claude-*`） | 无 | 无 ✓ | 无 ✓ |
| UUID nonce | 无 | 无 ✓ | 无 ✓ |
| 疑似签发时间 varint | 无 | 无 ✓ | 无 ✓ |
| `x-amzn-requestid` 与签名内 UUID 对应 | 不适用 | 签名内无 UUID | 签名内无 UUID |
| 5 条签名 sha256 去重 | — | 5/5 唯一 | 5/5 唯一 |

两渠道都是**原样透传**：既没有 coo复签/5000 早期那种可对齐的明文信封头，也没有签名剥离或复用。

### 会话绑定验证（R2）

两渠道 R2（把 R1 的 assistant content 原样回传 + "继续。"）都返回 200 且产生新签名：签名在同对话内可正常回放，跨对话（把 A 对话签名放进 B 对话）本轮未测——与此前对 Bedrock 原生的认知一致，非探测重点。

## 五、行为差异清单（工程视角）

1. **thinking 参数策略**：awsb 原样透传 `thinking.enabled`；lyy 拦截并要求 `thinking.adaptive` + `output_config.effort`。对接 lyy 必须按 adaptive 写，且简单题目可能不产生 thinking 块（hard 题 thinking_tokens=0）。
2. **延迟特征**：awsb 请求秒级返回；lyy TLS 握手 ~10s、弱链路，客户端超时要放宽（120s 实测不够稳）。
3. **代理链**：awsb 一层网关（new-api rc.52，无 server/via 头）；lyy 客户端 → Caddy → nginx(带 SERVERID 粘滞) → new-api 自建分支（rc.51/restore-close-gates）→ Bedrock。
4. **签名侧无差异**：若做签名对齐/伪造研究，两渠道的基线数据可以互为印证，同一套原生形态模板。

## 六、原始产物索引

- awsb：`responses.json` + `artifacts/R{1,2,3}_*.sig00.{b64,bin,hex,meta.json,tree.txt}`
- lyy：同结构，另有两份日志：
  - `sig-probe-lyy-hdr-20261223.log`（enabled 模式失败记录，含 400 原文）
  - `sig-probe-lyy-adaptive-20261223.log`（adaptive 模式完整输出）
