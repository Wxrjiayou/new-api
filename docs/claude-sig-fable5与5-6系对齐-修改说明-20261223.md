# fable-5 与 5-6 系签名形态对齐 · 修改说明

2026-12-23 · 分支 `feat/dev-awsb`（基于 `486983a85`）· 状态：**代码与测试已完成、全绿，待提交**
上游文档：`claude-sig-viper形态对齐-开发报告.md`（总体设计）· `viper3-thinking-signatures.md`（参照基线）· `5000-viper对齐后签名探测-20261222.md`（上线复测）

## 一、背景

两件事同时发生：

1. `viper3-thinking-signatures.md` 于 12-23 新增 **claude-opus-5-6 / claude-sonnet-5-6** 两个模型的签名解析块；
2. 5000 渠道开通了 **claude-fable-5** 供给（`/v1/models` 从 13 → 14 个），此前因未配价一直无法探测、签发器也未收录。

需要把这三个模型的官转签发形态对齐 viper3 参考。

## 二、实测记录（claude_sig_probe.py 三次请求法，2026-12-23）

### claude-fable-5 @ 5000（原始响应存 `sig_out_fable5_20261223/`）

当前为**原样透传**（不在签发器任何表内），上游 e7b3c94d 分区的原生形态与 viper3 参考差异明显：

| 维度 | 5000 原生实测 | viper3 参考 | 判定 |
|---|---|---|---|
| 顶层信封 | f1=2（`CAIS`） | f1=2（`CAIS`） | ✓ 一致 |
| 头部版本 | **f1=16** | f1=36 | ✗ |
| f11 identity | **每签随机 UUID nonce**（R1/R2/R3 三个不同值） | 固定 workspace UUID | ✗（`d0d4611be` 修掉的指纹在透传态复现） |
| f5 摘要 | 64B，每签不同 | 64B | ✓ |
| f6 / f7 / f8 | `claude-fable-5` / 1 / thinking | 同 | ✓ |
| f19 / f21 | **缺失** | f19(16B) / f21 | ✗ |
| f24 / f27 | **缺失** | 58B / 96B（与 opus-5、sonnet-5 同一套字节） | ✗ |
| 内层 body | R1 出现**双 f2**（812B+12B）+ f5=73B；R2/R3 常规单 f2=12B + f5 大载荷 | 单 f2=12B | R1 为原生 peculiar 样本 |

R2 原样回传续聊 HTTP 200（真签名闭环正常）；原生头部无 f21 → `signed_at` 空。

### claude-sonnet-5-6 / claude-opus-5-6 @ 5000

- 实测 HTTP **503**（"The model is currently unavailable"，R1/R3 一致）：网关认识模型名但**无上游供给**，`/v1/models` 不含两者，取不到实测签名；
- 参照 viper3 文档 12-23 新增解析块，两者均为 **compact 信封**：顶层 f1=4（`CAQS`）+ 头部 `[1=36, 3=2, 7=1, 8="thinking"]`，与 5-5 系完全同款；
- 因此按参考形态做**预对齐**：供给开通后自动生效。

## 三、修改设计（`relay/channel/claude/claude_sig_official.go`）

### 3.1 5-6 系：compact 白名单扩容（2 行）

`officialCompactModels` 增加：

```go
"claude-opus-5-6":   1,
"claude-sonnet-5-6": 1,
```

compact 分支按**服务模型名**（`info.UpstreamModelName`）或原件 f6 裁决、不看原件布局——5000 上供给后，无论上游给 compact 还是 full 原件，都签成参考的 compact 信封。

### 3.2 fable-5：官转专属 full 模型能力

fable-5 没有 Bedrock 参照，不能进 `bedrockModelTable`（会污染 AWSB 分支）。改法是把 `officialModelExtras` 升格为**也能独立授权签发**：

- 结构体新增 `headerF7 uint64`（仅供无 Bedrock 表条目的模型使用）；
- 新条目：

```go
"claude-fable-5": {headerF7: 1, f24: officialF24, f27: officialF27, outerF1: 2, hasOuterF1: true},
```

f24/f27 直接复用既有 viper3 字节常量（viper3 的 fable-5/opus-5/sonnet-5 三模型这两段逐字节相同，无需新常量）；无 f10（参考里没有）；CAIS 信封顶层 f1=2。

### 3.3 `issueOfficialSignature` full 分支的两级回退

```
name = 原件 f6（有）或 服务模型名（无 f6 时）
entry, found := bedrockModelTable[name]
extras, official := officialModelExtras[name]
未命中 bedrock 表时：
    extras 命中 → 用 extras.headerF7 构造 entry，按 viper3 形态签发（fable-5 路径）
    都不命中   → 透传（原行为）
```

附带收益：**表内模型 + compact 原件**（如未来某分区给 opus-4-7 发 compact）也能按服务模型名签出参考 full 形态，不再透传泄漏。

### 3.4 明确不动的部分

- AWSB 分支零改动（不查 compact 白名单、不查 extras，fable-5/5-6 在 AWSB 渠道维持透传）；
- identity 仍为固定组织 UUID 常量（fable-5 原生的随机 nonce f11 被替换）；
- f5 照旧复制原件、f21 照旧复制/回退；
- 还原闭环、origin tag、prefix bind、message_id 重写全部与形态无关，不受影响。

## 四、签发后形态对照（三模型）

| 模型 | 签发件形态 | 与 viper3 参考 |
|---|---|---|
| claude-fable-5 | `CAIS` + full：f1=36, f3=2, f5(复制64B), f6/f19=`claude-fable-5`, f7=1, f8, f11=组织常量, f21, **f24/f27** | 结构一致；identity 值仍是 e7b3c94d（账号归属差异，只能路由解决） |
| claude-opus-5-6 | `CAQS` + compact：顶层4 + [1=36,3=2,7=1,8=thinking] | 一致 |
| claude-sonnet-5-6 | 同上 | 一致 |

## 五、测试（`claude_normalize_test.go`）

- `TestOfficialClaudeSignatureCompactModels`：模型列表 5 → **7**（含 opus-5-6 / sonnet-5-6），每模型断言 CAQS 前缀、顶层4、头部恰为 [1,3,7,8]、十字段缺席、尺寸剖面、字节级还原；
- `TestOfficialClaudeSignatureViperExtensions` 新增两个子测试：
  - **fable-5 原生形态 → 参考形态**：用实测原生布局做原件（顶层2 + 头 f1=16 + 随机 nonce f11 + 无 f19/f21/f24/f27），断言签发件 CAIS/版本36/f5 复制/f11=组织常量/f19/f21 回退/f24/f27 字节级/无 f10/f28 + 还原往返；
  - **表内模型 + compact 原件 → 按服务名签 full**：opus-4-7 回退路径，断言 f6=服务名、f7=0 来自表、无 f5、还原往返。

验证：`gofmt` / `go build ./...` 干净；`go test ./relay/... ./model/ -count=1` 无失败；官转三测试函数 14 个子用例全过。

## 六、已知取舍与后续

1. **fable-5 的 f21**：原生无 f21 → 签发件回退 `now`（签龄恒 0 的既有边界，与 5.5 系 compact 原件同理）；
2. **R1 双 f2 原生样本**：签发件按参考单 f2 布局归一，该类样本签发件总长小于原件（R2/R3 常规样本尺寸剖面精确保留）；
3. **5-6 系供给开通后**需复测：跑 `claude_sig_probe.py --channel 5000 --model claude-sonnet-5-6 / claude-opus-5-6`，预期 CAQS + compact；同时复测 fable-5 应从原生透传态变为 CAIS 参考形态；
4. 部署依赖不变：`CLAUDE_SIG_ORIGIN_SECRET` 必配，Redis 共享。
