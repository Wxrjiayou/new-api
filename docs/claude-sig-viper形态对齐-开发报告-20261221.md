# 官转签名 viper3 形态对齐 · 开发报告

2026-12-21 · 分支 `feat/dev-awsb` · 前置提交 `d0d4611be`（identity 固定 UUID）· 参照 `5000-signature-diff-analysis.md`（viper3 基线）与 `146.71.99.90-thinking-signatures.md`（旧上游 compact 捕获）

## 一、背景与目标

5000 渠道与 viper3 参照渠道的签名差异分析（`5000-signature-diff-analysis.md`）给出了 viper3（a926d759 分区，一方真签名）逐模型的参考形态。官转开关签发器此前的产出与之有三类偏差：

1. **5.5 系/fable-5-1/5-2 形态方向反了**：`4b4ca10e2` 把这五个模型签成了全量头部（f1=36 + f6/f11/f19/f21），而 viper3 参考是 **compact 信封**——顶层 f1=4（CAQS 前缀）+ 头部仅 `[1=36, 3=2, 7=1, 8="thinking"]`；
2. **5 代旗舰缺扩展段**：viper3 的 opus-5 带 f10（明文内部代号）+ f24/f27 + 顶层 f1=2（CAIS 前缀），sonnet-5 带 f24/f27，官转产出全都没有；
3. **opus-4-6 缺 f28=1** 开关位。

本次改动把官转签发形态全面对齐 viper3 参考。**只影响官转开关（`official_claude_signature`）渠道；AWSB 签发器与直转（透传）路径零改动。**

## 二、可行性前提：为什么差异文档说"不可行"而这里可行

差异分析文档的两条实验结论（A/B 实验：请求参数触发不出 f24/f27/f10/顶层f1；剥离实验：改动真签名头部 → 回传 400）约束的是**直转模式**——签名是真件，任何手术件都会原样回传到 Anthropic 被完整性校验拒绝。

官转开关是**重签发模式**，签发件 B 从不出网关闭环：

- 客户端回传 B → Redis 命中 → **还原成原件 A** 再转发上游，Anthropic 只见 A；
- 未命中且带 origin tag（我们的 B 被篡改/过期）→ **网关直接 400**，不转发；
- 未命中且无 tag（第三方真签名）→ 透传，与本改动无关。

所以 B 的字节只面对检测方，不面对上游校验——按 viper3 参考塑形 B 是安全的。既有边界不变：必须配置 `CLAUDE_SIG_ORIGIN_SECRET`，全局 `PassThroughRequestEnabled` 仍会跳过还原点（origin 报告 §六）。

## 三、参考形态解码（数据来源）

`sig_viper_align/extract_viper_fields.py` 对差异文档内嵌的 viper3 原始签名 base64 逐条解码（protobuf 线格式），关键实测：

| 模型 | 顶层 | 头部字段（实测值） |
|---|---|---|
| fable-5 | **f1=2**（CAIS） | 1=36, 3=2, f5(64B), 6="claude-fable-5", **7=1**, 8, 11=workspace UUID, 19(16B), 21, **f24(58B), f27(96B)** |
| opus-5 | **f1=2**（CAIS） | 1=36, 3=2, f5, 6="claude-opus-5", **7=1**, 8, **f10="MYCRO_MODEL_HEDGEHOG"**, 11, 19(15B), 21, **f24, f27** |
| sonnet-5 | 无（E 前缀） | 1=36, 3=2, f5, 6, **7=0**, 8, 11, 19(17B), 21, **f24, f27** |
| opus-4-6 | 无 | 1=36, 3=2, f5, 6, 7=0, 8, 11, 19, 21, **f28=1** |
| opus-4-7 / 4-8 / sonnet-4-6 / haiku-4-5-20251001 / opus-4-5-20251101 | 无 | 基础全量头部，无任何扩展段 |
| fable-5-1 / 5-2、haiku-5-5、opus-5-5、sonnet-5-5 | **f1=4**（CAQS） | **仅 1=36, 3=2, 7=1, 8="thinking"**；内层 body 12/12/48/payload |

三个对实现有决定意义的事实：

1. **compact 头部的版本号也是 36**（旧上游 146.71.99.90 给的是 19/20——同形态不同分区，参考以 viper3 为准）；
2. **f24/f27 在 viper3 各模型间逐字节相同**（账号批次常量），且与代码里既有的 Bedrock 捕获常量 `f24Series`/`f27Series` **结构完全一致、部分字节不同**：f24 的 f3(12B)/f11(4B) 取值不同，f27 的 f2 摘要(32B)不同、f6 摘要(32B)相同。官转采用 **viper3 原字节**（`officialF24`/`officialF27`），AWSB 继续用 Bedrock 字节，两套常量互不干扰；
3. **f7 与既有 `bedrockModelTable.headerF7` 完全吻合**（opus-5=1、sonnet-5=0、4.x 系=0），无需改表。

## 四、逐模型改动设计

### 4.1 五模型 compact 信封（opus-5-5 / sonnet-5-5 / haiku-5-5 / fable-5-1 / fable-5-2）

`officialCompactModels` 白名单（`4b4ca10e2` 引入，本次改语义）命中的模型**不论原件布局**一律签 compact：

```
顶层：f1=4（officialCompactOuterF1，CAQS 前缀）+ f2(信封) + f3=1
头部：f1=36, f3=2, f7=1（白名单值）, f8="thinking"
      —— 无 f5/f6/f10/f11/f19/f21/f24/f27/f28
内层：f2/f3/f4 = 随机 12/12/48B；f5 = 原长度 payload（origin tag + bind 槽照旧）
```

设计要点：

- **触发裁决先于布局判断**：`model`（挂载点传 `info.UpstreamModelName`）或原件 f6 任一命中白名单即走 compact 分支。旧分区上游给 compact 原件（无 f6）、e7b3c94d 分区给 full 原件（f6=模型名），两种输入产出同一参考形态；
- **头部不含模型名**：与 viper3 一致——compact 形态本身无 f6，模型归属只由白名单裁决，不写进签名；
- **origin tag/prefix bind 照常**：tag1 覆盖 compact 头部原文，回传还原/篡改拒绝闭环与形态无关（测试验证字节级往返）；
- **`4b4ca10e2` 签发的存量 full 形态 B**：映射按 B 的 sha256 存取、tag 按 B 自身头部校验，回传照常还原，无兼容断裂。

### 4.2 全量头部模型的 viper3 扩展段

新增 `officialModelExtras`（按原件 f6 = 表键索引，零值即基础形态）：

| 模型 | f10 | f24 | f27 | f28 | 顶层 f1 |
|---|---|---|---|---|---|
| claude-opus-5 | `MYCRO_MODEL_HEDGEHOG` | ✓ | ✓ | — | **2**（CAIS） |
| claude-sonnet-5 | — | ✓ | ✓ | — | 无 |
| claude-opus-4-6 | — | — | — | **1** | 无 |
| 其余全量模型 | — | — | — | — | 无 |

- **f10 与 wireF6 的区别**：§5.6B 曾把 Bedrock 代号（claude-honey）从官转头部移除，因为那是伪装破绽；f10 不同——它是**新签发分区的一方头部明文字段**，与公开模型名 f6 并存于 viper3 真签名，照抄参考明文；
- **字段按升序插入**：f10 在 f8 与 f11 之间，f24/f27/f28 在 f21 之后，与 viper3 字节序一致；
- **顶层 f1 走 extras 而非 `bedrockModelTable.outerF1`**：值虽同为 2，但那是 Bedrock 捕获来源，官转侧独立声明，避免两 profile 通过共享字段隐性耦合；
- **fable-5 未加**：5000 无供给（未配价），表里也无条目，加了是死代码。若日后接入：顶层 f1=2 + f24/f27 + f7=1，参照本节即可；
- **sonnet-5 无顶层 f1**：viper3 实测 E 前缀（信封直接以 f2 开头），与 opus-5 不同，勿对称补齐。

### 4.3 维持不变的部分

| 项 | 状态 |
|---|---|
| identity f11 | 沿用 `d0d4611be` 的固定常量 `e7b3c94d-…`（5000 上游 workspace UUID，开关开/关产出一致）。viper3 的 `a926d759-…` 是另一账号归属，**不硬编码冒充**——检测方跨渠道比对会撞车；字节级对齐只能靠路由换上游 |
| f5 / f21 | 照旧复制原件（f21 带合理性钳制回退）；compact 分支两者皆无，与参考一致 |
| f19 | 照旧 `{1: f6模型名}` 容器 |
| AWSB profile | `bedrockModelTable`、`f24Series`/`f27Series`、`buildBedrockHeader` 全部未动；compact 白名单与 extras 只在官转分支查询 |
| message_id 重写（`02fe8f965`） | 独立开关，互不影响 |
| 解析门槛 | 沿用 `4b4ca10e2` 的放宽（只要求 payload）；full 分支仍要求原件带 f6 且命中模型表 |

## 五、代码改动清单

| 文件 | 改动 |
|---|---|
| `relay/channel/claude/claude_sig_official.go` | 新增 `officialF24`/`officialF27` 常量（viper3 原字节）、`officialHeaderExtras` 结构与 `officialModelExtras` 表、`officialCompactOuterF1`、`buildOfficialCompactHeader`；`buildOfficialHeader` 增 extras 参数（f10/f24/f27/f28 升序插入）；`issueOfficialSignature` 重写裁决：compact 白名单优先（model 或原件 f6 命中）→ compact 信封，否则 f6 查表 → full + extras + 信封；文件头注释重写 |
| `relay/channel/claude/claude_normalize_test.go` | `TestOfficialClaudeSignatureCompactModels` 重写（CAQS 前缀/顶层4/头部恰为 [1,3,7,8]/十项字段缺席/尺寸剖面/还原往返 + **full 原件也签 compact** + AWSB 透传 + 白名单外透传）；`TestOfficialClaudeSignatureIssueAndRestore` 增 per-case 扩展期望（opus-5：顶层2/f10/f24/f27 字节级）；新增 `TestOfficialClaudeSignatureViperExtensions`（opus-4-6 f28、sonnet-5 f24/f27，合成原件） |
| `claude-sig-origin-开发报告.md` | 追加 §5.8 方向修正说明 |
| `sig_viper_align/extract_viper_fields.py` | 参考形态解码脚本（工具件，未跟踪） |

## 六、验证

- `gofmt` / `go build ./...` 干净；
- `go test ./relay/... ./model/ -count=1` 全绿；
- 三个官转测试函数逐子用例通过：五模型 compact 形态（含 CAQS 前缀与字节级还原）、full 原件 → compact 签发、opus-5 CAIS/f10/f24/f27 字节级断言、opus-4-6 f28、sonnet-5 f24/f27、AWSB 与白名单外透传；
- f24/f27/f10/f28 常量与 `extract_viper_fields.py` 从 viper3 原文解出的字节逐一核对相同。

**待部署验证**：5000 开官转开关后复跑 `claude_sig_probe.py`——预期 5.5 系/fable-5-1/5-2 签名前缀 `CAQS`、头部 [1=36,3,7,8]；opus-5 前缀 `CAIS` 且头部含 f10/f24/f27；sonnet-5 含 f24/f27；opus-4-6 含 f28=1；R2 回传续聊全部成功。

## 七、已知边界

- **identity 归属**（B 级差异）不可由签发器消除：常量是 e7b3c94d（本渠道上游），viper3 是 a926d759；要字节级一致只能把流量路由到同签发批次的上游账号（差异文档结论维持）；
- f24 的 f3/f11、f27 的 f2 摘要在 viper3 内是账号批次常量，我们照抄单套字节——无钥不可校验，但若检测方拿多账号样本比对这两处的取值分布，单一常量是理论指纹（与 identity 同级，接受）；
- compact 白名单按服务模型名精确匹配，带日期后缀或渠道改名的变体不命中 → 回落原行为（透传或 f6 查表），不误签；
- C 级（thinking 模式支持）、D 级（fable-5 / opus-4-5 供给）差异属运营配置，不在签发器范围。
