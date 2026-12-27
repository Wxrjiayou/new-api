# BDRK 12.6｜5000 实例兼容性验收 · 2026-12-26

**结论：暂缓全量放行。** Sonnet 5.6 和 Opus 5.6 的 Python SDK 原样续聊已恢复。手写 SSE 聚合器仍会把 `text_delta.signature` 空字段带入历史，在下一轮触发 400。先修复或隔离该路径，再验收放行。

采集：2026-12-26T18:59:50+08:00 至 2026-12-26T19:12:42+08:00。有效批次中有 2262 条记录（含清单、拒绝和超时），逐条证据见 [JSONL](BDRK-12.6-20261226.jsonl)。L 为文件行号，不等于付费调用次数。

运行镜像 `ghcr.io/wxrjiayou/new-api:12.6`，镜像 ID `sha256:4fbd1c6edb3cb8d63467b8d5d504da6b5cd593f866f881cfea115e47e1d91611`，容器启动于 2026-12-26 18:55:52（UTC+8），5000 → 3000。运行二进制出现 `cleanBedrockBlock` 和 `normalizeBedrockHistory`，确认含新版逻辑；镜像未标注 revision，不能逐字核验 1db76119d。D 使用主机校验的 SSH 隧道。

| 分类 | 判断及影响 | 下一步 |
| --- | --- | --- |
| 可建议灰度 | 无组合达到完整放行门槛 | Python SDK 的成功只覆盖已测路径 |
| 暂停放行 | 5.6 手写 SSE 及其后续普通/流式请求 | 修正增量字段和旧历史兼容；若不能隔离客户端则暂停两款的相关流式路径 |
| 证据不足 | A 超时、D 实际开关、恢复链路及实际结算未闭环 | 补齐后再决定灰度 |
| 上游限制 | priority 只看到 B 接受但回报 standard，未证明生效 | 不得将 HTTP 200 当作优先服务已启用 |
| 暂缓风险 | Redis 过期、重启、多实例及故障 | 按约定不测，不作独立阻断 |

## 环境与样本口径

| 渠道 | 职责 | 入口 | 模型列表 | 13 款覆盖 | 清单证据 |
| --- | --- | --- | --- | --- | --- |
| A | 补充参考 | https://api.lyyueqian.tech | TimeoutError×1, 200×1 | 13 | L14、L155 |
| B | 核心参考 | https://awsbedrockapi.com | 200×1 | 13 | L9 |
| C | 原始上游 | https://ccooapi.top | 200×1 | 13 | L8 |
| D | 开发验收实例 | http://146.71.99.90:5000 | 200×1 | 13 | L7 |

L1–L6：首次预检误用了环境变量名，已排除。改用用户指定文档按域名匹配后重新取清单。A 连续超时后停发；停止混合批次时在途请求可能没有落盘。首批扩展采集器记录冲突，重跑后仅统计已记录请求；原调用可能产生费用。有 1 行并发写入损坏，排除后按用例检查缺项；partial_ 为被替代的不完整轨迹。客户端不自动重试；同一渠道独立历史，超时约 45 秒。D 消费记录中的渠道编号不等于开关值，未证明固定 C 路由或 100/000 对照。


## 01–04｜Python SDK 2.25.0 签名形态及原样续聊

每格目标 10 个首轮。计算 27×34−19×12，第二轮在首轮基础上加 2。Haiku 4.5 启用 1024 思考预算，其他模型为 adaptive。SDK 按已设置字段完整回传。有效签名指首轮有非空签名且请求成功；往返指该样本的第二轮正常返回，不要求第二轮再生成签名。未生成签名的响应不能证明恢复。

| 渠道 | 首轮成功/记录 | 首轮有效签名 | 有效签名续聊成功/已发 | 缺续轮 | SSE 聚合相等/非空块 | 首轮答案精确匹配/成功 |
| --- | --- | --- | --- | --- | --- | --- |
| A | 2/28 | 2 | 1/2 | 0 | 2/2 | 2/2 |
| B | 260/260 | 258 | 258/258 | 0 | 129/129 | 258/260 |
| C | 260/260 | 259 | 259/259 | 0 | 130/130 | 258/260 |
| D | 260/260 | 256 | 255/255 | 1 | 129/129 | 253/260 |

下表长度按最小/中位/最大。空思考与非空签名可同时发生。仅验证外部编码及分片拼接，不解析签名内部，也不以不同请求的随机内容判错。

| 模型 | 模式 | 渠道 | 成功/首轮 | 无思考/空思考/无非空签名 | Base64 合法/非空 | 字符数 | 解码字节 | 往返成功/有效 | 首轮证据 |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| claude-haiku-4-5 | 普通 | A | 0/1 | 0/0/0 | 0/0 | — | — | 0/0 | L202 |
| claude-haiku-4-5 | 普通 | B | 10/10 | 0/0/0 | 10/10 | 760/804/844 | 570/602/631 | 10/10 | L82、L432、L647、L844、L1087、L1347、L1570、L1846、L2003、L2158 |
| claude-haiku-4-5 | 普通 | C | 10/10 | 0/0/0 | 10/10 | 1160/1346/1500 | 868/1007.5/1124 | 10/10 | L90、L459、L653、L860、L1101、L1355、L1584、L1854、L2009、L2165 |
| claude-haiku-4-5 | 普通 | D | 10/10 | 0/0/0 | 10/10 | 920/1280/1580 | 690/959/1185 | 10/10 | L86、L443、L648、L857、L1098、L1353、L1583、L1851、L2007、L2159 |
| claude-haiku-4-5 | SSE | A | 0/1 | 0/0/0 | 0/0 | — | — | 0/0 | L206 |
| claude-haiku-4-5 | SSE | B | 10/10 | 0/0/0 | 10/10 | 1156/1292/1400 | 867/969/1050 | 10/10 | L96、L473、L654、L869、L1106、L1357、L1605、L1857、L2011、L2164 |
| claude-haiku-4-5 | SSE | C | 10/10 | 0/0/0 | 10/10 | 1204/1370/1604 | 903/1027/1202 | 10/10 | L95、L470、L657、L871、L1105、L1360、L1604、L1861、L2012、L2167 |
| claude-haiku-4-5 | SSE | D | 10/10 | 0/0/0 | 10/10 | 1136/1230/1388 | 852/921.5/1041 | 10/10 | L93、L468、L656、L864、L1100、L1356、L1588、L1855、L2010、L2166 |
| claude-haiku-4-5-20251001 | 普通 | A | 0/1 | 0/0/0 | 0/0 | — | — | 0/0 | L203 |
| claude-haiku-4-5-20251001 | 普通 | B | 10/10 | 0/0/0 | 10/10 | 792/836/908 | 592/626.5/680 | 10/10 | L98、L458、L658、L870、L1102、L1358、L1595、L1856、L2013、L2168 |
| claude-haiku-4-5-20251001 | 普通 | C | 10/10 | 0/0/0 | 10/10 | 528/1184/1360 | 394/888/1019 | 10/10 | L103、L472、L661、L887、L1112、L1364、L1600、L1863、L2020、L2172 |
| claude-haiku-4-5-20251001 | 普通 | D | 10/10 | 0/0/0 | 10/10 | 1132/1304/1608 | 847/976.5/1205 | 10/10 | L91、L474、L660、L882、L1108、L1366、L1607、L1862、L2018、L2173 |
| claude-haiku-4-5-20251001 | SSE | A | 0/1 | 0/0/0 | 0/0 | — | — | 0/0 | L204 |
| claude-haiku-4-5-20251001 | SSE | B | 10/10 | 0/0/0 | 10/10 | 1132/1322/1628 | 848/991/1221 | 10/10 | L108、L482、L668、L895、L1128、L1380、L1627、L1873、L2028、L2189 |
| claude-haiku-4-5-20251001 | SSE | C | 10/10 | 0/0/0 | 10/10 | 1140/1328/1504 | 854/995.5/1128 | 10/10 | L109、L484、L675、L897、L1131、L1383、L1629、L1875、L2029、L2185 |
| claude-haiku-4-5-20251001 | SSE | D | 10/10 | 0/0/0 | 10/10 | 1212/1244/1664 | 908/933/1247 | 10/10 | L104、L476、L665、L888、L1114、L1375、L1613、L1865、L2022、L2176 |
| claude-haiku-5-5 | 普通 | A | 0/1 | 0/0/0 | 0/0 | — | — | 0/0 | L209 |
| claude-haiku-5-5 | 普通 | B | 10/10 | 1/9/1 | 9/9 | 916/1040/1220 | 686/779/914 | 9/9 | L106、L488、L671、L892、L1125、L1376、L1625、L1870、L2026、L2179 |
| claude-haiku-5-5 | 普通 | C | 10/10 | 0/10/0 | 10/10 | 984/1122/1408 | 737/840/1055 | 10/10 | L112、L490、L672、L891、L1130、L1379、L1634、L1872、L2025、L2182 |
| claude-haiku-5-5 | 普通 | D | 10/10 | 1/9/1 | 9/9 | 880/1084/1308 | 659/813/979 | 9/9 | L105、L480、L669、L893、L1124、L1378、L1619、L1867、L2024、L2181 |
| claude-haiku-5-5 | SSE | A | 0/1 | 0/0/0 | 0/0 | — | — | 0/0 | L214 |
| claude-haiku-5-5 | SSE | B | 10/10 | 1/9/1 | 9/9 | 964/1140/1276 | 721/853/957 | 9/9 | L117、L491、L677、L912、L1144、L1387、L1636、L1877、L2037、L2188 |
| claude-haiku-5-5 | SSE | C | 10/10 | 0/10/0 | 10/10 | 960/1138/1348 | 719/852.5/1010 | 10/10 | L119、L494、L681、L913、L1143、L1391、L1643、L1881、L2034、L2191 |
| claude-haiku-5-5 | SSE | D | 10/10 | 1/9/1 | 9/9 | 964/1192/1420 | 721/892/1064 | 9/9 | L116、L493、L673、L899、L1134、L1381、L1635、L1876、L2033、L2184 |
| claude-opus-4-6 | 普通 | A | 0/2 | 0/0/0 | 0/0 | — | — | 0/0 | L200、L397 |
| claude-opus-4-6 | 普通 | B | 10/10 | 0/0/0 | 10/10 | 852/1098/1768 | 638/822.5/1325 | 10/10 | L19、L298、L585、L794、L1024、L1267、L1493、L1785、L1959、L2110 |
| claude-opus-4-6 | 普通 | C | 10/10 | 0/0/0 | 10/10 | 872/1050/1276 | 654/785.5/956 | 10/10 | L29、L307、L586、L796、L1026、L1269、L1496、L1793、L1960、L2114 |
| claude-opus-4-6 | 普通 | D | 10/10 | 0/0/0 | 10/10 | 332/980/1296 | 249/733.5/970 | 10/10 | L20、L297、L587、L795、L1027、L1268、L1495、L1787、L1956、L2113 |
| claude-opus-4-6 | SSE | A | 0/2 | 0/0/0 | 0/0 | — | — | 0/0 | L198、L412 |
| claude-opus-4-6 | SSE | B | 10/10 | 0/0/0 | 10/10 | 964/1434/1972 | 723/1073.5/1479 | 10/10 | L33、L323、L590、L803、L1031、L1291、L1500、L1810、L1969、L2118 |
| claude-opus-4-6 | SSE | C | 10/10 | 0/0/0 | 10/10 | 860/1128/1828 | 644/844.5/1369 | 10/10 | L34、L336、L594、L802、L1033、L1293、L1503、L1804、L1964、L2122 |
| claude-opus-4-6 | SSE | D | 10/10 | 0/0/0 | 10/10 | 432/904/1224 | 322/677/918 | 10/10 | L31、L312、L588、L799、L1029、L1277、L1498、L1799、L1961、L2116 |
| claude-opus-4-7 | 普通 | A | 0/1 | 0/0/0 | 0/0 | — | — | 0/0 | L215 |
| claude-opus-4-7 | 普通 | B | 10/10 | 0/10/0 | 10/10 | 508/578/740 | 381/432.5/554 | 10/10 | L122、L501、L687、L920、L1157、L1393、L1649、L1884、L2040、L2195 |
| claude-opus-4-7 | 普通 | C | 10/10 | 0/10/0 | 10/10 | 512/572/756 | 382/428/565 | 10/10 | L125、L499、L688、L919、L1159、L1395、L1659、L1888、L2041、L2198 |
| claude-opus-4-7 | 普通 | D | 10/10 | 0/10/0 | 10/10 | 368/588/744 | 276/440.5/558 | 10/10 | L120、L497、L685、L918、L1155、L1394、L1652、L1882、L2035、L2192 |
| claude-opus-4-7 | SSE | A | 1/1 | 0/1/0 | 1/1 | 316/316/316 | 236/236/236 | 0/1 | L207 |
| claude-opus-4-7 | SSE | B | 10/10 | 0/10/0 | 10/10 | 536/722/896 | 401/541/672 | 10/10 | L129、L502、L690、L923、L1162、L1400、L1664、L1891、L2047、L2199 |
| claude-opus-4-7 | SSE | C | 10/10 | 0/10/0 | 10/10 | 496/640/896 | 371/479.5/672 | 10/10 | L130、L504、L691、L925、L1165、L1399、L1663、L1894、L2046、L2203 |
| claude-opus-4-7 | SSE | D | 10/10 | 0/10/0 | 10/10 | 460/598/760 | 344/446.5/568 | 10/10 | L128、L503、L689、L922、L1161、L1398、L1660、L1889、L2043、L2200 |
| claude-opus-4-8 | 普通 | A | 0/1 | 0/0/0 | 0/0 | — | — | 0/0 | L218 |
| claude-opus-4-8 | 普通 | B | 10/10 | 0/10/0 | 10/10 | 500/544/764 | 373/408/571 | 10/10 | L133、L508、L693、L931、L1168、L1405、L1673、L1895、L2052、L2207 |
| claude-opus-4-8 | 普通 | C | 10/10 | 0/10/0 | 10/10 | 480/622/736 | 359/465.5/552 | 10/10 | L137、L511、L698、L934、L1171、L1408、L1672、L1897、L2054、L2208 |
| claude-opus-4-8 | 普通 | D | 10/10 | 0/10/0 | 10/10 | 516/612/712 | 387/458.5/532 | 10/10 | L132、L505、L692、L926、L1169、L1401、L1670、L1893、L2050、L2204 |
| claude-opus-4-8 | SSE | A | 1/1 | 0/1/0 | 1/1 | 472/472/472 | 353/353/353 | 1/1 | L260 |
| claude-opus-4-8 | SSE | B | 10/10 | 0/10/0 | 10/10 | 584/668/816 | 436/501/611 | 10/10 | L141、L516、L707、L944、L1192、L1411、L1684、L1902、L2059、L2213 |
| claude-opus-4-8 | SSE | C | 10/10 | 0/10/0 | 10/10 | 492/646/760 | 367/482.5/570 | 10/10 | L176、L518、L708、L939、L1190、L1413、L1693、L1905、L2060、L2215 |
| claude-opus-4-8 | SSE | D | 10/10 | 0/10/0 | 10/10 | 460/502/904 | 344/376/678 | 10/10 | L142、L515、L705、L938、L1191、L1412、L1682、L1899、L2053、L2210 |
| claude-opus-5 | 普通 | A | 0/1 | 0/0/0 | 0/0 | — | — | 0/0 | L289 |
| claude-opus-5 | 普通 | B | 10/10 | 0/10/0 | 10/10 | 592/900/1036 | 442/674.5/776 | 10/10 | L144、L521、L711、L943、L1196、L1424、L1698、L1910、L2064、L2218 |
| claude-opus-5 | 普通 | C | 10/10 | 0/10/0 | 10/10 | 480/666/896 | 360/499/672 | 10/10 | L147、L522、L710、L945、L1200、L1425、L1695、L1911、L2066、L2222 |
| claude-opus-5 | 普通 | D | 10/10 | 0/10/0 | 10/10 | 584/726/944 | 436/543/708 | 9/10 | L143、L519、L709、L942、L1197、L1423、L1699、L1906、L2061、L2216 |
| claude-opus-5 | SSE | A | 0/1 | 0/0/0 | 0/0 | — | — | 0/0 | L293 |
| claude-opus-5 | SSE | B | 10/10 | 0/10/0 | 10/10 | 716/836/1000 | 536/626.5/748 | 10/10 | L152、L529、L712、L949、L1204、L1433、L1706、L1914、L2070、L2225 |
| claude-opus-5 | SSE | C | 10/10 | 0/10/0 | 10/10 | 356/636/936 | 266/477/700 | 10/10 | L153、L528、L725、L951、L1206、L1435、L1707、L1917、L2072、L2226 |
| claude-opus-5 | SSE | D | 10/10 | 0/10/0 | 10/10 | 568/666/956 | 425/497.5/715 | 10/10 | L151、L523、L714、L946、L1202、L1428、L1704、L1913、L2068、L2224 |
| claude-opus-5-5 | 普通 | A | 0/1 | 0/0/0 | 0/0 | — | — | 0/0 | L292 |
| claude-opus-5-5 | 普通 | B | 10/10 | 0/10/0 | 10/10 | 996/1216/1256 | 745/910.5/941 | 10/10 | L158、L534、L741、L961、L1212、L1442、L1724、L1919、L2076、L2230 |
| claude-opus-5-5 | 普通 | C | 10/10 | 1/9/1 | 9/9 | 964/1152/1240 | 723/863/928 | 9/9 | L161、L535、L742、L963、L1213、L1444、L1726、L1922、L2075、L2232 |
| claude-opus-5-5 | 普通 | D | 10/10 | 0/10/0 | 10/10 | 960/1178/1412 | 720/882.5/1058 | 10/10 | L154、L533、L739、L958、L1210、L1443、L1717、L1916、L2071、L2228 |
| claude-opus-5-5 | SSE | A | 0/1 | 0/0/0 | 0/0 | — | — | 0/0 | L296 |
| claude-opus-5-5 | SSE | B | 10/10 | 0/10/0 | 10/10 | 960/1132/1420 | 719/848/1064 | 10/10 | L164、L539、L746、L964、L1217、L1448、L1732、L1928、L2083、L2237 |
| claude-opus-5-5 | SSE | C | 10/10 | 0/10/0 | 10/10 | 904/1124/1276 | 677/842.5/955 | 10/10 | L165、L541、L744、L966、L1228、L1449、L1733、L1929、L2085、L2240 |
| claude-opus-5-5 | SSE | D | 10/10 | 0/10/0 | 10/10 | 860/1170/1392 | 644/876/1042 | 10/10 | L162、L537、L743、L965、L1225、L1447、L1729、L1924、L2079、L2235 |
| claude-opus-5-6 | 普通 | A | 0/1 | 0/0/0 | 0/0 | — | — | 0/0 | L201 |
| claude-opus-5-6 | 普通 | B | 10/10 | 0/10/0 | 10/10 | 988/1064/1320 | 739/796/988 | 10/10 | L44、L348、L591、L797、L1030、L1289、L1534、L1805、L1967、L2120 |
| claude-opus-5-6 | 普通 | C | 10/10 | 0/10/0 | 10/10 | 908/1142/1260 | 681/855.5/945 | 10/10 | L43、L354、L593、L800、L1032、L1286、L1509、L1808、L1968、L2123 |
| claude-opus-5-6 | 普通 | D | 10/10 | 0/10/0 | 10/10 | 1024/1116/1364 | 768/837/1023 | 10/10 | L45、L338、L589、L798、L1028、L1285、L1497、L1802、L1962、L2121 |
| claude-opus-5-6 | SSE | A | 0/1 | 0/0/0 | 0/0 | — | — | 0/0 | L196 |
| claude-opus-5-6 | SSE | B | 10/10 | 0/10/0 | 10/10 | 968/1108/1380 | 724/829.5/1034 | 10/10 | L53、L395、L621、L814、L1063、L1308、L1531、L1819、L1977、L2129 |
| claude-opus-5-6 | SSE | C | 10/10 | 0/10/0 | 10/10 | 928/1134/1436 | 695/850.5/1076 | 10/10 | L56、L396、L622、L817、L1061、L1312、L1513、L1825、L1976、L2132 |
| claude-opus-5-6 | SSE | D | 10/10 | 0/10/0 | 10/10 | 992/1106/1432 | 742/828/1074 | 10/10 | L46、L384、L613、L812、L1060、L1306、L1511、L1818、L1972、L2125 |
| claude-sonnet-4-6 | 普通 | A | 0/1 | 0/0/0 | 0/0 | — | — | 0/0 | L197 |
| claude-sonnet-4-6 | 普通 | B | 10/10 | 0/0/0 | 10/10 | 908/1052/1260 | 679/787/944 | 10/10 | L62、L405、L623、L819、L1064、L1316、L1535、L1827、L1980、L2138 |
| claude-sonnet-4-6 | 普通 | C | 10/10 | 0/0/0 | 10/10 | 804/1054/1232 | 603/789.5/923 | 10/10 | L67、L410、L627、L824、L1065、L1317、L1532、L1828、L1984、L2139 |
| claude-sonnet-4-6 | 普通 | D | 10/10 | 0/0/0 | 10/10 | 384/456/1000 | 287/340/749 | 10/10 | L58、L404、L626、L821、L1067、L1318、L1517、L1826、L1982、L2137 |
| claude-sonnet-4-6 | SSE | A | 0/1 | 0/0/0 | 0/0 | — | — | 0/0 | L199 |
| claude-sonnet-4-6 | SSE | B | 10/10 | 0/0/0 | 10/10 | 688/1070/1600 | 514/800.5/1199 | 10/10 | L72、L414、L630、L826、L1070、L1321、L1540、L1831、L1986、L2142 |
| claude-sonnet-4-6 | SSE | C | 10/10 | 0/0/0 | 10/10 | 832/1064/1460 | 624/796/1095 | 10/10 | L73、L440、L628、L829、L1078、L1325、L1550、L1834、L1992、L2144 |
| claude-sonnet-4-6 | SSE | D | 10/10 | 0/0/0 | 10/10 | 384/492/1052 | 287/367.5/789 | 10/10 | L68、L413、L629、L825、L1071、L1320、L1536、L1829、L1985、L2141 |
| claude-sonnet-5 | 普通 | A | 0/1 | 0/0/0 | 0/0 | — | — | 0/0 | L282 |
| claude-sonnet-5 | 普通 | B | 10/10 | 0/10/0 | 10/10 | 784/832/1040 | 586/624/778 | 10/10 | L171、L546、L747、L970、L1240、L1456、L1740、L1933、L2088、L2243 |
| claude-sonnet-5 | 普通 | C | 10/10 | 0/10/0 | 10/10 | 500/640/852 | 375/479/637 | 10/10 | L172、L547、L759、L971、L1231、L1455、L1739、L1934、L2090、L2244 |
| claude-sonnet-5 | 普通 | D | 10/10 | 1/9/1 | 9/9 | 588/768/892 | 441/574/668 | 9/9 | L169、L544、L745、L967、L1229、L1450、L1738、L1930、L2086、L2241 |
| claude-sonnet-5 | SSE | A | 0/1 | 0/0/0 | 0/0 | — | — | 0/0 | L417 |
| claude-sonnet-5 | SSE | B | 10/10 | 0/10/0 | 10/10 | 720/840/996 | 539/628.5/747 | 10/10 | L175、L561、L773、L990、L1246、L1460、L1749、L1935、L2092、L2248 |
| claude-sonnet-5 | SSE | C | 10/10 | 0/10/0 | 10/10 | 488/642/848 | 366/479.5/634 | 10/10 | L181、L559、L776、L993、L1248、L1463、L1757、L1940、L2094、L2250 |
| claude-sonnet-5 | SSE | D | 10/10 | 0/10/0 | 10/10 | 584/732/996 | 436/548.5/746 | 10/10 | L174、L551、L775、L988、L1245、L1462、L1746、L1937、L2091、L2245 |
| claude-sonnet-5-5 | 普通 | A | 0/1 | 0/0/0 | 0/0 | — | — | 0/0 | L394 |
| claude-sonnet-5-5 | 普通 | B | 10/10 | 0/10/0 | 10/10 | 996/1098/1608 | 745/823/1205 | 10/10 | L184、L564、L778、L995、L1256、L1473、L1765、L1946、L2100、L2253 |
| claude-sonnet-5-5 | 普通 | C | 10/10 | 0/10/0 | 10/10 | 988/1176/1260 | 740/881.5/944 | 10/10 | L190、L565、L777、L996、L1252、L1474、L1767、L1947、L2103、L2255 |
| claude-sonnet-5-5 | 普通 | D | 10/10 | 0/10/0 | 10/10 | 996/1198/1256 | 747/897.5/942 | 10/10 | L183、L562、L779、L994、L1250、L1465、L1762、L1941、L2097、L2249 |
| claude-sonnet-5-5 | SSE | A | 0/1 | 0/0/0 | 0/0 | — | — | 0/0 | L383 |
| claude-sonnet-5-5 | SSE | B | 10/10 | 0/10/0 | 10/10 | 1000/1186/1416 | 749/887.5/1061 | 10/10 | L188、L571、L780、L997、L1258、L1479、L1773、L1951、L2106、L2261 |
| claude-sonnet-5-5 | SSE | C | 10/10 | 0/10/0 | 10/10 | 908/1040/1324 | 679/779.5/993 | 10/10 | L191、L572、L784、L998、L1260、L1481、L1778、L1952、L2108、L2262 |
| claude-sonnet-5-5 | SSE | D | 10/10 | 0/10/0 | 10/10 | 960/1106/1268 | 719/829.5/949 | 10/10 | L186、L569、L781、L1000、L1257、L1475、L1772、L1949、L2104、L2259 |
| claude-sonnet-5-6 | 普通 | A | 0/1 | 0/0/0 | 0/0 | — | — | 0/0 | L205 |
| claude-sonnet-5-6 | 普通 | B | 10/10 | 0/10/0 | 10/10 | 924/1070/1336 | 692/801/1000 | 10/10 | L71、L433、L636、L832、L1083、L1326、L1551、L1832、L1990、L2143 |
| claude-sonnet-5-6 | 普通 | C | 10/10 | 0/10/0 | 10/10 | 928/1190/1360 | 694/891/1020 | 10/10 | L75、L434、L638、L833、L1084、L1340、L1556、L1842、L1989、L2145 |
| claude-sonnet-5-6 | 普通 | D | 10/10 | 1/9/1 | 9/9 | 952/1092/1264 | 714/819/948 | 9/9 | L70、L437、L632、L831、L1082、L1323、L1541、L1830、L1988、L2140 |
| claude-sonnet-5-6 | SSE | A | 0/1 | 0/0/0 | 0/0 | — | — | 0/0 | L208 |
| claude-sonnet-5-6 | SSE | B | 10/10 | 0/10/0 | 10/10 | 972/1104/1264 | 728/826/948 | 10/10 | L84、L436、L644、L841、L1088、L1345、L1558、L1845、L2001、L2157 |
| claude-sonnet-5-6 | SSE | C | 10/10 | 0/10/0 | 10/10 | 932/1060/1236 | 699/793/926 | 10/10 | L83、L435、L645、L845、L1092、L1346、L1566、L1847、L2002、L2156 |
| claude-sonnet-5-6 | SSE | D | 10/10 | 0/10/0 | 10/10 | 1016/1128/1360 | 761/845/1019 | 10/10 | L81、L438、L643、L840、L1085、L1344、L1555、L1843、L1997、L2155 |

## 5.6 专项｜同一模型，不同聚合方式

| 模型 | 场景 | 结果 | 证据 |
| --- | --- | --- | --- |
| claude-opus-5-6 | 旧版5.6 SDK原样续聊复测 | 200×2 | L12、L13 |
| claude-opus-5-6 | 旧历史兼容 | 200×2 | L15、L22 |
| claude-opus-5-6 | 连续10轮 | 200×10 | L18、L23、L28、L32、L37、L42、L51、L55、L61、L65 |
| claude-opus-5-6 | journey_sse | 200×1, 400×1 | L406、L407 |
| claude-opus-5-6 | journey | 200×2, 400×1 | L446、L447、L448 |
| claude-opus-5-6 | filtered_journey_sse | 200×7 | L1135、L1136、L1137、L1138、L1139、L1140、L1141 |
| claude-opus-5-6 | filtered_journey | 200×7 | L1182、L1183、L1184、L1185、L1186、L1187、L1188 |
| claude-sonnet-5-6 | 旧版5.6 SDK原样续聊复测 | 200×2 | L10、L11 |
| claude-sonnet-5-6 | 旧历史兼容 | 200×2 | L16、L24 |
| claude-sonnet-5-6 | 连续10轮 | 200×10 | L17、L21、L27、L30、L36、L41、L49、L54、L60、L64 |
| claude-sonnet-5-6 | journey_sse | 200×1, 400×1 | L478、L479 |
| claude-sonnet-5-6 | journey | 200×2, 400×1 | L603、L604、L605 |
| claude-sonnet-5-6 | filtered_journey_sse | 200×7 | L1233、L1234、L1235、L1236、L1237、L1238、L1239 |
| claude-sonnet-5-6 | filtered_journey | 200×7 | L1278、L1279、L1280、L1281、L1282、L1283、L1284 |

`旧历史兼容` 向首轮 thinking 加入 citations:null；`filtered_` 仅在本地去掉跨类型空字段，是定位对照，不能替代原始验收。10 轮的预期末值为 744。

| 模型 | 渠道 | text_delta 键与值类型 | thinking_delta 键与值类型 | 原样往返 | 证据 |
| --- | --- | --- | --- | --- | --- |
| claude-opus-5-6 | B | {'type': 'str', 'text': 'str'} | {'type': 'str', 'thinking': 'empty'} | 200×2 | L1006、L1007 |
| claude-opus-5-6 | C | {'type': 'str', 'text': 'str'} | {'type': 'str', 'thinking': 'empty'} | 200×2 | L1009、L1010 |
| claude-opus-5-6 | D | {'type': 'str', 'text': 'str', 'thinking': 'empty', 'partial_json': 'empty', 'signature': 'empty'} | {'type': 'str', 'thinking': 'empty', 'text': 'empty', 'partial_json': 'empty', 'signature': 'empty'} | 200×1, 400×1 | L991、L992 |
| claude-sonnet-5-6 | B | {'type': 'str', 'text': 'str'} | {'type': 'str', 'thinking': 'empty'} | 200×2 | L1057、L1058 |
| claude-sonnet-5-6 | C | {'type': 'str', 'text': 'str'} | {'type': 'str', 'thinking': 'empty'} | 200×2 | L1072、L1073 |
| claude-sonnet-5-6 | D | {'type': 'str', 'text': 'str', 'thinking': 'empty', 'partial_json': 'empty', 'signature': 'empty'} | {'type': 'str', 'thinking': 'empty', 'text': 'empty', 'partial_json': 'empty', 'signature': 'empty'} | 200×1, 400×1 | L1012、L1013 |

复现：在 `/v1/messages` 使用 adaptive Thinking、max_tokens=1536、stream=true，按块索引累加所有出现的 text/thinking/signature 字段，再把完整 assistant 历史发送给同一模型。D 的 text 块开始时只有 type、text，但 text_delta 带空 signature。逐键累加会生成 `{"type":"text","text":"…","signature":"","thinking":""}`。错误指出 text.signature 多余，不足以说明密码学签名损坏。建议增量按类型输出，历史仅清理已知跨类型空占位；合法思考签名和引用保持原样。


## 05、11｜七轮任务与长会话

| 模型 | 普通 | SSE | 交替 | 15 轮 | 30 轮 |
| --- | --- | --- | --- | --- | --- |
| claude-haiku-4-5 | 7/7 L772 | 7/7 L724 | 7/7 L733 | — | — |
| claude-haiku-4-5-20251001 | 7/7 L880 | 7/7 L756 | 7/7 L911 | — | — |
| claude-haiku-5-5 | 7/7 L868 | 7/7 L852 | 7/7 L980 | — | — |
| claude-opus-4-6 | 7/7 L424 | 7/7 L431 | 7/7 L457 | 15/15 L1292 | — |
| claude-opus-4-7 | 7/7 L1023 | 7/7 L1049 | 7/7 L1047 | — | — |
| claude-opus-4-8 | 7/7 L1153 | 7/7 L1121 | 7/7 L1178 | — | — |
| claude-opus-5 | 7/7 L1305 | 7/7 L1224 | 7/7 L1276 | — | — |
| claude-opus-5-5 | 7/7 L1373 | 7/7 L1339 | 7/7 L1420 | — | — |
| claude-opus-5-6 | 7/7 L467 | R2 中断 L407 | R3 中断 L448 | R2 中断 L962 | R2 中断 L985 |
| claude-sonnet-4-6 | 7/7 L620 | 7/7 L558 | 7/7 L612 | 14/15 L1350 | — |
| claude-sonnet-5 | 7/7 L1472 | 7/7 L1439 | 7/7 L1491 | — | — |
| claude-sonnet-5-5 | 7/7 L1565 | 7/7 L1526 | 7/7 L1594 | — | — |
| claude-sonnet-5-6 | 7/7 L582 | R2 中断 L479 | R3 中断 L605 | R2 中断 L1313 | R2 中断 L1328 |

七轮分别检查单工具 A、并行 A/B、结果 ID 和续聊；长会话使用模拟文件与错误修复，核对工具输入和 ORBIT-17。轮数只代表请求完成，未逐字审阅所有模型回答。模拟工具不能覆盖真实 Claude Code 文件修改及测试。


## 08–09｜协议和参数差异

下表顺序为 A / B / C / D，— 表示缺测。越界温度使用 SSE；冲突为 temperature=0.5 同时 top_p=0.9；零值和缺失指 max_tokens。拒绝越界值本身不是故障。重点留意服务层回报和零值差异。

| 模型 | priority（状态:回报） | 温度 2 | 冲突 | 零值 | 缺失 |
| --- | --- | --- | --- | --- | --- |
| claude-haiku-4-5 | — / 200:standard / 400 / 400 | — / 400 / 400 / 400 | — / 400 / 400 / 400 | — / 200 / 400 / 400 | — / 400 / 400 / 400 |
| claude-haiku-4-5-20251001 | — / 200:standard / 400 / 400 | — / 400 / 400 / 400 | — / 400 / 400 / 400 | — / 200 / 400 / 400 | — / 400 / 400 / 400 |
| claude-haiku-5-5 | — / 200:standard / 400 / 400 | — / 400 / 400 / 400 | — / 400 / 400 / 400 | — / 200 / 400 / 400 | — / 400 / 400 / 400 |
| claude-opus-4-6 | — / 200:standard / 400 / 400 | — / 400 / 400 / 400 | — / 400 / 400 / 400 | — / 200 / 400 / 400 | — / 400 / 400 / 400 |
| claude-opus-4-7 | — / 200:standard / 400 / 400 | — / 400 / 400 / 400 | — / 400 / 400 / 400 | — / 200 / 400 / 400 | — / 400 / 400 / 400 |
| claude-opus-4-8 | — / 200:standard / 400 / 400 | — / 400 / 400 / 400 | — / 400 / 400 / 400 | — / 200 / 400 / 400 | — / 400 / 400 / 400 |
| claude-opus-5 | — / 200:standard / 400 / 400 | — / 400 / 400 / 400 | — / 400 / 400 / 400 | — / 200 / 400 / 400 | — / 400 / 400 / 400 |
| claude-opus-5-5 | — / 200:standard / 400 / 400 | — / 400 / 400 / 400 | — / 400 / 400 / 400 | — / 200 / 400 / 400 | — / 400 / 400 / 400 |
| claude-opus-5-6 | — / 200:standard / 400 / 400 | — / 400 / 400 / 400 | — / 400 / 400 / 400 | — / 200 / 400 / 400 | — / 400 / 400 / 400 |
| claude-sonnet-4-6 | — / 200:standard / 400 / 400 | — / 400 / 400 / 400 | — / 400 / 400 / 400 | — / 200 / 400 / 400 | — / 400 / 400 / 400 |
| claude-sonnet-5 | — / 200:standard / 400 / 400 | — / 400 / 400 / 400 | — / 400 / 400 / 400 | — / 200 / 400 / 400 | — / 400 / 400 / 400 |
| claude-sonnet-5-5 | — / 200:standard / 400 / 400 | — / 400 / 400 / 400 | — / 400 / 400 / 400 | — / 200 / 400 / 400 | — / 400 / 400 / 400 |
| claude-sonnet-5-6 | — / 200:standard / 400 / 400 | — / 400 / 400 / 400 | — / 400 / 400 / 400 | — / 200 / 400 / 400 | — / 400 / 400 / 400 |

## 10｜隔离前缀缓存与消费记录

| 模型 | TTL | 轮 | 输入/输出 | 创建总量 | 5m + 1h | 读 | 日志条数 | 额度单位 | 证据 |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| claude-opus-4-6 | 1h | 1 | 9/4 | 7392 | 0 + 7392 | 0 | 1 | 37033 | L804 |
| claude-opus-4-6 | 1h | 2 | 9/4 | 0 | 0 + 0 | 7392 | 0 | — | L815 |
| claude-opus-4-6 | 5m | 1 | 9/4 | 7392 | 7392 + 0 | 0 | 1 | 23173 | L757 |
| claude-opus-4-6 | 5m | 2 | 9/4 | 0 | 0 + 0 | 7392 | 1 | 1921 | L789 |
| claude-opus-4-6 | mixed | 1 | 9/4 | 14780 | 7389 + 7391 | 0 | 1 | 60118 | L696 |
| claude-opus-4-6 | mixed | 2 | 9/4 | 0 | 0 + 0 | 14780 | 1 | 3768 | L715 |
| claude-opus-5-6 | 1h | 1 | 13/4 | 8314 | 0 + 8314 | 0 | 1 | 33322 | L806 |
| claude-opus-5-6 | 1h | 2 | 13/4 | 0 | 0 + 0 | 8314 | 0 | — | L818 |
| claude-opus-5-6 | 5m | 1 | 13/4 | 8314 | 8314 + 0 | 0 | 1 | 20851 | L760 |
| claude-opus-5-6 | 5m | 2 | 13/4 | 0 | 0 + 0 | 8314 | 1 | 897 | L786 |
| claude-opus-5-6 | mixed | 1 | 13/4 | 16628 | 8312 + 8316 | 0 | 1 | 54110 | L695 |
| claude-opus-5-6 | mixed | 2 | 13/4 | 0 | 0 + 0 | 16628 | 1 | 1729 | L726 |
| claude-sonnet-4-6 | 1h | 1 | 9/4 | 7393 | 0 + 7393 | 0 | 0 | — | L915 |
| claude-sonnet-4-6 | 1h | 2 | 9/4 | 0 | 0 + 0 | 7393 | 0 | — | L933 |
| claude-sonnet-4-6 | 5m | 1 | 9/4 | 7393 | 7393 + 0 | 0 | 0 | — | L872 |
| claude-sonnet-4-6 | 5m | 2 | 9/4 | 0 | 0 + 0 | 7393 | 0 | — | L890 |
| claude-sonnet-4-6 | mixed | 1 | 9/4 | 14782 | 7390 + 7392 | 0 | 0 | — | L830 |
| claude-sonnet-4-6 | mixed | 2 | 9/4 | 0 | 0 + 0 | 14782 | 0 | — | L853 |
| claude-sonnet-5-6 | 1h | 1 | 13/4 | 8316 | 0 + 8316 | 0 | 0 | — | L924 |
| claude-sonnet-5-6 | 1h | 2 | 13/4 | 0 | 0 + 0 | 8316 | 0 | — | L941 |
| claude-sonnet-5-6 | 5m | 1 | 13/4 | 8316 | 8316 + 0 | 0 | 0 | — | L886 |
| claude-sonnet-5-6 | 5m | 2 | 13/4 | 0 | 0 + 0 | 8316 | 0 | — | L900 |
| claude-sonnet-5-6 | mixed | 1 | 13/4 | 16632 | 8314 + 8318 | 0 | 0 | — | L837 |
| claude-sonnet-5-6 | mixed | 2 | 13/4 | 0 | 0 + 0 | 16632 | 0 | — | L858 |

首轮写入与次轮读取相等且非零：12/12 组；创建分项合计等于创建总量：24/24 笔；关联到唯一消费记录：10/24 笔，其中输入输出数量一致 10/10 笔。

普通缓存对照存在首轮已命中，不能据此证明冷写入；以上 SSE 独立前缀用于排除共享缓存干扰。按请求 ID 摘要关联当前令牌的日志。仅凭回报和日志无法复算有效价格、同次 C 用量、预扣、退款及最终余额。实际扣费 BLOCKED。未验证 TTL 到期重建。


## 失败证据｜脱敏原始响应与无响应记录

**L14 · A · - · 实际可用模型清单 · R—**　HTTP 无，46321 ms；TimeoutError。

无可用原始响应正文。末事件：未记录。

**L196 · A · claude-opus-5-6 · SSE · R1**　HTTP 无，45264 ms；APITimeoutError。

无可用原始响应正文。末事件：未记录。

**L197 · A · claude-sonnet-4-6 · 普通 · R1**　HTTP 无，45340 ms；APITimeoutError。

无可用原始响应正文。末事件：未记录。

**L198 · A · claude-opus-4-6 · SSE · R1**　HTTP 无，45341 ms；APITimeoutError。

无可用原始响应正文。末事件：未记录。

**L199 · A · claude-sonnet-4-6 · SSE · R1**　HTTP 无，46377 ms；APITimeoutError。

无可用原始响应正文。末事件：未记录。

**L200 · A · claude-opus-4-6 · 普通 · R1**　HTTP 无，47275 ms；APITimeoutError。

无可用原始响应正文。末事件：未记录。

**L201 · A · claude-opus-5-6 · 普通 · R1**　HTTP 无，48295 ms；APITimeoutError。

无可用原始响应正文。末事件：未记录。

**L202 · A · claude-haiku-4-5 · 普通 · R1**　HTTP 无，45297 ms；APITimeoutError。

无可用原始响应正文。末事件：未记录。

**L203 · A · claude-haiku-4-5-20251001 · 普通 · R1**　HTTP 无，45298 ms；APITimeoutError。

无可用原始响应正文。末事件：未记录。

**L204 · A · claude-haiku-4-5-20251001 · SSE · R1**　HTTP 无，45318 ms；APITimeoutError。

无可用原始响应正文。末事件：未记录。

**L205 · A · claude-sonnet-5-6 · 普通 · R1**　HTTP 无，48395 ms；APITimeoutError。

无可用原始响应正文。末事件：未记录。

**L206 · A · claude-haiku-4-5 · SSE · R1**　HTTP 无，49463 ms；APITimeoutError。

无可用原始响应正文。末事件：未记录。

**L208 · A · claude-sonnet-5-6 · SSE · R1**　HTTP 无，75996 ms；APITimeoutError。

无可用原始响应正文。末事件：未记录。

**L209 · A · claude-haiku-5-5 · 普通 · R1**　HTTP 无，45298 ms；APITimeoutError。

无可用原始响应正文。末事件：未记录。

**L214 · A · claude-haiku-5-5 · SSE · R1**　HTTP 无，46345 ms；APITimeoutError。

无可用原始响应正文。末事件：未记录。

**L215 · A · claude-opus-4-7 · 普通 · R1**　HTTP 无，45307 ms；APITimeoutError。

无可用原始响应正文。末事件：未记录。

**L218 · A · claude-opus-4-8 · 普通 · R1**　HTTP 无，45258 ms；APITimeoutError。

无可用原始响应正文。末事件：未记录。

**L246 · A · claude-opus-4-7 · SSE · R2**　HTTP 无，48311 ms；APITimeoutError。

无可用原始响应正文。末事件：['content_block_stop:0:']。

**L282 · A · claude-sonnet-5 · 普通 · R1**　HTTP 无，21070 ms；APITimeoutError。

无可用原始响应正文。末事件：未记录。

**L289 · A · claude-opus-5 · 普通 · R1**　HTTP 无，46296 ms；APITimeoutError。

无可用原始响应正文。末事件：未记录。

**L292 · A · claude-opus-5-5 · 普通 · R1**　HTTP 无，45287 ms；APITimeoutError。

无可用原始响应正文。末事件：未记录。

**L293 · A · claude-opus-5 · SSE · R1**　HTTP 无，46327 ms；APITimeoutError。

无可用原始响应正文。末事件：未记录。

**L296 · A · claude-opus-5-5 · SSE · R1**　HTTP 无，46386 ms；APITimeoutError。

无可用原始响应正文。末事件：未记录。

**L383 · A · claude-sonnet-5-5 · SSE · R1**　HTTP 无，45341 ms；APITimeoutError。

无可用原始响应正文。末事件：未记录。

**L394 · A · claude-sonnet-5-5 · 普通 · R1**　HTTP 无，52377 ms；APITimeoutError。

无可用原始响应正文。末事件：未记录。

**L397 · A · claude-opus-4-6 · 普通 · R1**　HTTP 无，46274 ms；APITimeoutError。

无可用原始响应正文。末事件：未记录。

**L407 · D · claude-opus-5-6 · journey_sse · R2**　HTTP 400，1045 ms；。

```json
{"error":{"type":"\u003cnil\u003e","message":"InvokeModelWithResponseStream: operation error Bedrock Runtime: InvokeModelWithResponseStream, https response error StatusCode: 400, RequestID: [脱敏], ValidationException: messages.1.content.1.text.signature: Extra inputs are not permitted (request id: [脱敏])"},"type":"error"}
```

**L412 · A · claude-opus-4-6 · SSE · R1**　HTTP 无，50323 ms；APITimeoutError。

无可用原始响应正文。末事件：未记录。

**L417 · A · claude-sonnet-5 · SSE · R1**　HTTP 无，84281 ms；APITimeoutError。

无可用原始响应正文。末事件：未记录。

**L448 · D · claude-opus-5-6 · journey · R3**　HTTP 400，1316 ms；。

```json
{"error":{"type":"\u003cnil\u003e","message":"InvokeModel: operation error Bedrock Runtime: InvokeModel, https response error StatusCode: 400, RequestID: [脱敏], ValidationException: messages.3.content.1.text.signature: Extra inputs are not permitted (request id: [脱敏])"},"type":"error"}
```

**L479 · D · claude-sonnet-5-6 · journey_sse · R2**　HTTP 400，1144 ms；。

```json
{"error":{"type":"\u003cnil\u003e","message":"InvokeModelWithResponseStream: operation error Bedrock Runtime: InvokeModelWithResponseStream, https response error StatusCode: 400, RequestID: [脱敏], ValidationException: messages.1.content.1.text.signature: Extra inputs are not permitted (request id: [脱敏])"},"type":"error"}
```

**L605 · D · claude-sonnet-5-6 · journey · R3**　HTTP 400，1025 ms；。

```json
{"error":{"type":"\u003cnil\u003e","message":"InvokeModel: operation error Bedrock Runtime: InvokeModel, https response error StatusCode: 400, RequestID: [脱敏], ValidationException: messages.3.content.1.text.signature: Extra inputs are not permitted (request id: [脱敏])"},"type":"error"}
```

**L962 · D · claude-opus-5-6 · long15 · R2**　HTTP 400，1584 ms；。

```json
{"error":{"type":"\u003cnil\u003e","message":"InvokeModel: operation error Bedrock Runtime: InvokeModel, https response error StatusCode: 400, RequestID: [脱敏], ValidationException: messages.1.content.1.text.signature: Extra inputs are not permitted (request id: [脱敏])"},"type":"error"}
```

**L985 · D · claude-opus-5-6 · long30 · R2**　HTTP 400，751 ms；。

```json
{"error":{"type":"\u003cnil\u003e","message":"InvokeModel: operation error Bedrock Runtime: InvokeModel, https response error StatusCode: 400, RequestID: [脱敏], ValidationException: messages.1.content.1.text.signature: Extra inputs are not permitted (request id: [脱敏])"},"type":"error"}
```

**L992 · D · claude-opus-5-6 · wire_thinking_sse · R2**　HTTP 400，1058 ms；。

```json
{"error":{"type":"\u003cnil\u003e","message":"InvokeModelWithResponseStream: operation error Bedrock Runtime: InvokeModelWithResponseStream, https response error StatusCode: 400, RequestID: [脱敏], ValidationException: messages.1.content.1.text.signature: Extra inputs are not permitted (request id: [脱敏])"},"type":"error"}
```

**L1013 · D · claude-sonnet-5-6 · wire_thinking_sse · R2**　HTTP 400，734 ms；。

```json
{"error":{"type":"\u003cnil\u003e","message":"InvokeModelWithResponseStream: operation error Bedrock Runtime: InvokeModelWithResponseStream, https response error StatusCode: 400, RequestID: [脱敏], ValidationException: messages.1.content.1.text.signature: Extra inputs are not permitted (request id: [脱敏])"},"type":"error"}
```

**L1313 · D · claude-sonnet-5-6 · long15 · R2**　HTTP 400，1043 ms；。

```json
{"error":{"type":"\u003cnil\u003e","message":"InvokeModel: operation error Bedrock Runtime: InvokeModel, https response error StatusCode: 400, RequestID: [脱敏], ValidationException: messages.1.content.1.text.signature: Extra inputs are not permitted (request id: [脱敏])"},"type":"error"}
```

**L1328 · D · claude-sonnet-5-6 · long30 · R2**　HTTP 400，754 ms；。

```json
{"error":{"type":"\u003cnil\u003e","message":"InvokeModel: operation error Bedrock Runtime: InvokeModel, https response error StatusCode: 400, RequestID: [脱敏], ValidationException: messages.1.content.1.text.signature: Extra inputs are not permitted (request id: [脱敏])"},"type":"error"}
```


## 参数拒绝原文｜同类按渠道和错误正文合并

D · priority · HTTP 400 · L221、L259、L311、L362、L1494、L1553、L1597、L1626、L1661、L1690、L1720、L1754、L1782

```text
{"error":{"type":"\u003cnil\u003e","message":"InvokeModel: operation error Bedrock Runtime: InvokeModel, https response error StatusCode: 400, RequestID: [脱敏], ValidationException: The provided service tier is not supported for this model."},"type":"error"}
```

C · priority · HTTP 400 · L222

```text
{"type":"error","error":{"type":"invalid_request_error","message":"service_tier: Input should be 'auto' or 'standard_only'"},"request_id":"req-1798283065051083334"}
```

D · bad_stream · HTTP 400 · L227、L268、L324、L371、L1510、L1569、L1606、L1637、L1667、L1697、L1727、L1759、L1790

```text
{"error":{"type":"\u003cnil\u003e","message":"InvokeModelWithResponseStream: operation error Bedrock Runtime: InvokeModelWithResponseStream, https response error StatusCode: 400, RequestID: [脱敏], ValidationException: temperature: range: 0..1"},"type":"error"}
```

D · conflict · HTTP 400 · L228、L270、L326、L373、L1524、L1572、L1609、L1639、L1671、L1703、L1734、L1764、L1795

```text
{"error":{"type":"\u003cnil\u003e","message":"InvokeModel: operation error Bedrock Runtime: InvokeModel, https response error StatusCode: 400, RequestID: [脱敏], ValidationException: `temperature` and `top_p` cannot both be specified for this model. Please use only one."},"type":"error"}
```

B · bad_stream · HTTP 400 · L229、L273、L322、L372、L1512、L1575、L1614、L1644、L1674、L1702、L1736、L1769、L1794

```text
{"type":"error","error":{"type":"invalid_request_error","message":"temperature: range: 0..1"}}
```

C · bad_stream · HTTP 400 · L230

```text
{"type":"error","error":{"type":"invalid_request_error","message":"temperature: range: 0..1"},"request_id":"req-1798283066476984370"}
```

D · zero · HTTP 400 · L231、L274、L327、L376、L1533、L1578、L1616、L1648、L1680、L1711、L1741、L1771、L1801

```text
{"error":{"type":"\u003cnil\u003e","message":"InvokeModel: operation error Bedrock Runtime: InvokeModel, https response error StatusCode: 400, RequestID: [脱敏], ValidationException: max_tokens must be a positive integer"},"type":"error"}
```

C · conflict · HTTP 400 · L232

```text
{"type":"error","error":{"type":"invalid_request_error","message":"`temperature` and `top_p` cannot both be specified for this model. Please use only one."},"request_id":"req-1798283067295485274"}
```

B · conflict · HTTP 400 · L233、L329、L1528、L1581

```text
{"type":"error","error":{"type":"invalid_request_error","message":"`temperature` and `top_p` cannot both be specified for this model. Please use only one."}}
```

C · zero · HTTP 400 · L234

```text
{"type":"error","error":{"type":"invalid_request_error","message":"stream cannot be true when max_tokens is 0"},"request_id":"req-1798283068325387273"}
```

D · missing · HTTP 400 · L235、L277、L330、L378、L1539、L1585、L1622、L1654、L1686、L1715、L1748、L1777、L1807

```text
{"error":{"type":"\u003cnil\u003e","message":"InvokeModel: operation error Bedrock Runtime: InvokeModel, https response error StatusCode: 400, RequestID: [脱敏], ValidationException: max_tokens must be a positive integer"},"type":"error"}
```

C · missing · HTTP 400 · L236

```text
{"type":"error","error":{"type":"invalid_request_error","message":"max_tokens: Field required"},"request_id":"req-1798283069430344183"}
```

B · missing · HTTP 400 · L237、L281、L333、L382、L1547、L1596、L1628、L1658、L1691、L1722、L1753、L1786、L1812

```text
{"type":"error","error":{"type":"invalid_request_error","message":"max_tokens: Field required"}}
```

C · priority · HTTP 400 · L264

```text
{"type":"error","error":{"type":"invalid_request_error","message":"service_tier: Input should be 'auto' or 'standard_only'"},"request_id":"req-1798283093684664491"}
```

C · bad_stream · HTTP 400 · L269

```text
{"type":"error","error":{"type":"invalid_request_error","message":"temperature: range: 0..1"},"request_id":"req-1798283094709659980"}
```

C · conflict · HTTP 400 · L275

```text
{"type":"error","error":{"type":"invalid_request_error","message":"`temperature` is deprecated for this model."},"request_id":"req-1798283095837228717"}
```

B · conflict · HTTP 400 · L276、L375、L1621、L1650、L1681、L1713、L1744、L1775、L1806

```text
{"type":"error","error":{"type":"invalid_request_error","message":"`temperature` is deprecated for this model."}}
```

C · zero · HTTP 400 · L278

```text
{"type":"error","error":{"type":"invalid_request_error","message":"stream cannot be true when max_tokens is 0"},"request_id":"req-1798283096701648985"}
```

C · missing · HTTP 400 · L280

```text
{"type":"error","error":{"type":"invalid_request_error","message":"max_tokens: Field required"},"request_id":"req-1798283097582596836"}
```

C · priority · HTTP 400 · L318

```text
{"type":"error","error":{"type":"invalid_request_error","message":"service_tier: Input should be 'auto' or 'standard_only'"},"request_id":"req-1798283117863229454"}
```

C · bad_stream · HTTP 400 · L325

```text
{"type":"error","error":{"type":"invalid_request_error","message":"temperature: range: 0..1"},"request_id":"req-1798283118868330062"}
```

C · conflict · HTTP 400 · L328

```text
{"type":"error","error":{"type":"invalid_request_error","message":"`temperature` and `top_p` cannot both be specified for this model. Please use only one."},"request_id":"req-1798283119845298616"}
```

C · zero · HTTP 400 · L332

```text
{"type":"error","error":{"type":"invalid_request_error","message":"stream cannot be true when max_tokens is 0"},"request_id":"req-1798283120850818440"}
```

C · missing · HTTP 400 · L334

```text
{"type":"error","error":{"type":"invalid_request_error","message":"max_tokens: Field required"},"request_id":"req-1798283121670420543"}
```

C · priority · HTTP 400 · L369

```text
{"type":"error","error":{"type":"invalid_request_error","message":"service_tier: Input should be 'auto' or 'standard_only'"},"request_id":"req-1798283143061965851"}
```

C · bad_stream · HTTP 400 · L374

```text
{"type":"error","error":{"type":"invalid_request_error","message":"temperature: range: 0..1"},"request_id":"req-1798283144071924946"}
```

C · conflict · HTTP 400 · L377

```text
{"type":"error","error":{"type":"invalid_request_error","message":"`temperature` is deprecated for this model."},"request_id":"req-1798283144986310136"}
```

C · zero · HTTP 400 · L379

```text
{"type":"error","error":{"type":"invalid_request_error","message":"stream cannot be true when max_tokens is 0"},"request_id":"req-1798283145730344586"}
```

C · missing · HTTP 400 · L380

```text
{"type":"error","error":{"type":"invalid_request_error","message":"max_tokens: Field required"},"request_id":"req-1798283146530237684"}
```

C · priority · HTTP 400 · L1505

```text
{"type":"error","error":{"type":"invalid_request_error","message":"service_tier: Input should be 'auto' or 'standard_only'"},"request_id":"req-1798283388317698667"}
```

C · bad_stream · HTTP 400 · L1515

```text
{"type":"error","error":{"type":"invalid_request_error","message":"temperature: range: 0..1"},"request_id":"req-1798283391694912491"}
```

C · conflict · HTTP 400 · L1527

```text
{"type":"error","error":{"type":"invalid_request_error","message":"`temperature` and `top_p` cannot both be specified for this model. Please use only one."},"request_id":"req-1798283394064789229"}
```

C · zero · HTTP 400 · L1538

```text
{"type":"error","error":{"type":"invalid_request_error","message":"stream cannot be true when max_tokens is 0"},"request_id":"req-1798283395904271383"}
```

C · missing · HTTP 400 · L1548

```text
{"type":"error","error":{"type":"invalid_request_error","message":"max_tokens: Field required"},"request_id":"req-1798283397819803273"}
```

C · priority · HTTP 400 · L1557

```text
{"type":"error","error":{"type":"invalid_request_error","message":"service_tier: Input should be 'auto' or 'standard_only'"},"request_id":"req-1798283399258211485"}
```

C · bad_stream · HTTP 400 · L1574

```text
{"type":"error","error":{"type":"invalid_request_error","message":"temperature: range: 0..1"},"request_id":"req-1798283401119067755"}
```

C · conflict · HTTP 400 · L1582

```text
{"type":"error","error":{"type":"invalid_request_error","message":"`temperature` and `top_p` cannot both be specified for this model. Please use only one."},"request_id":"req-1798283402231641131"}
```

C · zero · HTTP 400 · L1586

```text
{"type":"error","error":{"type":"invalid_request_error","message":"stream cannot be true when max_tokens is 0"},"request_id":"req-1798283403238023152"}
```

C · missing · HTTP 400 · L1599

```text
{"type":"error","error":{"type":"invalid_request_error","message":"max_tokens: Field required"},"request_id":"req-1798283404306371920"}
```

C · priority · HTTP 400 · L1608

```text
{"type":"error","error":{"type":"invalid_request_error","message":"service_tier: Input should be 'auto' or 'standard_only'"},"request_id":"req-1798283405001881526"}
```

C · bad_stream · HTTP 400 · L1610

```text
{"error":{"message":"claude-haiku-5-5 does not support non-default temperature","type":"invalid_request_error"},"type":"error"}
```

C · conflict · HTTP 400 · L1620

```text
{"error":{"message":"claude-haiku-5-5 does not support non-default temperature","type":"invalid_request_error"},"type":"error"}
```

C · zero · HTTP 400 · L1623

```text
{"type":"error","error":{"type":"invalid_request_error","message":"stream cannot be true when max_tokens is 0"},"request_id":"req-1798283407578049653"}
```

C · missing · HTTP 400 · L1632

```text
{"type":"error","error":{"type":"invalid_request_error","message":"max_tokens: Field required"},"request_id":"req-1798283408461846972"}
```

C · priority · HTTP 400 · L1638

```text
{"type":"error","error":{"type":"invalid_request_error","message":"service_tier: Input should be 'auto' or 'standard_only'"},"request_id":"req-1798283409272773660"}
```

C · bad_stream · HTTP 400 · L1641

```text
{"type":"error","error":{"type":"invalid_request_error","message":"temperature: range: 0..1"},"request_id":"req-1798283409999829510"}
```

C · conflict · HTTP 400 · L1651

```text
{"type":"error","error":{"type":"invalid_request_error","message":"`temperature` is deprecated for this model."},"request_id":"req-1798283411024135690"}
```

C · zero · HTTP 400 · L1657

```text
{"type":"error","error":{"type":"invalid_request_error","message":"stream cannot be true when max_tokens is 0"},"request_id":"req-1798283411882851068"}
```

C · missing · HTTP 400 · L1662

```text
{"type":"error","error":{"type":"invalid_request_error","message":"max_tokens: Field required"},"request_id":"req-1798283412664635673"}
```

C · priority · HTTP 400 · L1669

```text
{"type":"error","error":{"type":"invalid_request_error","message":"service_tier: Input should be 'auto' or 'standard_only'"},"request_id":"req-1798283413477936062"}
```

C · conflict · HTTP 400 · L1683

```text
{"type":"error","error":{"type":"invalid_request_error","message":"`temperature` is deprecated for this model."},"request_id":"req-1798283415367417860"}
```

C · zero · HTTP 400 · L1687

```text
{"type":"error","error":{"type":"invalid_request_error","message":"stream cannot be true when max_tokens is 0"},"request_id":"req-1798283415940853647"}
```

C · missing · HTTP 400 · L1692

```text
{"type":"error","error":{"type":"invalid_request_error","message":"max_tokens: Field required"},"request_id":"req-1798283416671100520"}
```

C · priority · HTTP 400 · L1701

```text
{"type":"error","error":{"type":"invalid_request_error","message":"service_tier: Input should be 'auto' or 'standard_only'"},"request_id":"req-1798283417573785637"}
```

C · bad_stream · HTTP 400 · L1705

```text
{"type":"error","error":{"type":"invalid_request_error","message":"temperature: range: 0..1"},"request_id":"req-1798283418298760043"}
```

C · conflict · HTTP 400 · L1712

```text
{"type":"error","error":{"type":"invalid_request_error","message":"`temperature` is deprecated for this model."},"request_id":"req-1798283419098540630"}
```

C · zero · HTTP 400 · L1718

```text
{"type":"error","error":{"type":"invalid_request_error","message":"stream cannot be true when max_tokens is 0"},"request_id":"req-1798283419981352578"}
```

C · missing · HTTP 400 · L1725

```text
{"type":"error","error":{"type":"invalid_request_error","message":"max_tokens: Field required"},"request_id":"req-1798283420658476956"}
```

C · priority · HTTP 400 · L1730

```text
{"type":"error","error":{"type":"invalid_request_error","message":"service_tier: Input should be 'auto' or 'standard_only'"},"request_id":"req-1798283421598439155"}
```

C · bad_stream · HTTP 400 · L1735

```text
{"type":"error","error":{"type":"invalid_request_error","message":"temperature: range: 0..1"},"request_id":"req-1798283422297225941"}
```

C · conflict · HTTP 400 · L1743

```text
{"type":"error","error":{"type":"invalid_request_error","message":"`temperature` is deprecated for this model."},"request_id":"req-1798283423329163936"}
```

C · zero · HTTP 400 · L1751

```text
{"type":"error","error":{"type":"invalid_request_error","message":"stream cannot be true when max_tokens is 0"},"request_id":"req-1798283424123958145"}
```

C · missing · HTTP 400 · L1756

```text
{"type":"error","error":{"type":"invalid_request_error","message":"max_tokens: Field required"},"request_id":"req-1798283424882053264"}
```

C · priority · HTTP 400 · L1761

```text
{"type":"error","error":{"type":"invalid_request_error","message":"service_tier: Input should be 'auto' or 'standard_only'"},"request_id":"req-1798283425771002070"}
```

C · bad_stream · HTTP 400 · L1766

```text
{"type":"error","error":{"type":"invalid_request_error","message":"temperature: range: 0..1"},"request_id":"req-1798283426577852891"}
```

C · conflict · HTTP 400 · L1774

```text
{"type":"error","error":{"type":"invalid_request_error","message":"`temperature` is deprecated for this model."},"request_id":"req-1798283427608725983"}
```

C · zero · HTTP 400 · L1781

```text
{"type":"error","error":{"type":"invalid_request_error","message":"stream cannot be true when max_tokens is 0"},"request_id":"req-1798283428322695662"}
```

C · missing · HTTP 400 · L1783

```text
{"type":"error","error":{"type":"invalid_request_error","message":"max_tokens: Field required"},"request_id":"req-1798283429192432110"}
```

C · priority · HTTP 400 · L1792

```text
{"type":"error","error":{"type":"invalid_request_error","message":"service_tier: Input should be 'auto' or 'standard_only'"},"request_id":"req-1798283430301473914"}
```

C · bad_stream · HTTP 400 · L1796

```text
{"error":{"message":"claude-sonnet-5-5 does not support non-default temperature","type":"invalid_request_error"},"type":"error"}
```

C · conflict · HTTP 400 · L1803

```text
{"error":{"message":"claude-sonnet-5-5 does not support non-default temperature","type":"invalid_request_error"},"type":"error"}
```

C · zero · HTTP 400 · L1809

```text
{"type":"error","error":{"type":"invalid_request_error","message":"stream cannot be true when max_tokens is 0"},"request_id":"req-1798283432657202106"}
```

C · missing · HTTP 400 · L1811

```text
{"type":"error","error":{"type":"invalid_request_error","message":"max_tokens: Field required"},"request_id":"req-1798283433467867764"}
```

C · bad_stream · HTTP 400 · L2267

```text
{"type":"error","error":{"type":"invalid_request_error","message":"temperature: range: 0..1"},"request_id":"req-1798283559730085399"}
```


## 未闭环项与复测条件

• 04：未观察到同一请求的上游原块、映射建立、Redis 命中及下一轮真实出站；恢复率未知。不能用 HTTP 成功率替代。

• 07：尚无独立 D-off 与八组保存、刷新、切换证据。

• 08–09：未做完整参数排列、所有合法引用、多块及故障流；A 样本不足。

• 10：未确认隔离账户余额、价格、取消与重试退款。

• 11：TypeScript SDK、Claude Code、压缩及会话恢复未验。需补齐后才可按模型与客户端建议灰度。

