# 账号固定出站代理

## v1.15.8 代理池质量（可选）

### 操作与口径

1. 在「代理池」勾选线路，或不勾选时按当前筛选结果的**全部页**执行。已选但被筛掉的槽不会被自动移除。查看条数、可用预算和隐藏选择后再提交。支持取消、刷新后恢复进度、只重测失败项。一次最多 500 槽，排队加运行最多 1,000 项。
2. **国内模式**快速和完整都做 5 次轻量请求和一次独立出口查询，完整可额外下载 2 MiB。**自建模式**快速只回显 1 次；综合回显 5 次、最多下载 2 MiB；深度按主节点和另两地串行执行，每地 5 次回显，分别下载 2/3/3 MiB。每次重新建连，失败不借用其他代理或直连。关闭下载则只采样、不评级。深度只用主节点给主报告评分，辅节点单列。受限速度是下界，不计速度分。
3. 详情提供请求明细、近 24 h / 7 d / 30 d 历史、分时趋势和两份报告对比；勾选 2–4 条线路可对比近 15 分钟同口径结果。出口按地址族判断，同族成功少于 2 次不判变化。自建模式的出口归属只查本地授权库，缺库显示未知，ASN 组织不代表 ISP。检测成功不等于聊天成功。
4. 聊天只观察最终实际出站槽及其代际。A 失败后 B 成功只算 B 成功；最后直连不算代理。近 24 小时成功率为成功数 /（成功数 + 失败数），含上游错误。取消、未知单列；无样本不显示为 0%。队列丢样或观察不足 24 小时标覆盖不全。不开启测试聊天，不用于评分或路由。
5. 批量启停、手工高低速和删除与质量开关独立。先预览，5 分钟内按相同配置版本确认；占用或绑定中的槽不能删除，有冲突整批重做预览。停用会阻断绑定账号后续出站。分组、标签、到期时间导入仅接受 `id,group,tags,expires_at`，最多 500 行，请求体不超过 64 KiB。仅自建模式可从近期完整报告手动确认固定出口。导出 CSV 默认遮蔽出口，完整 IP 仅供授权管理员临时查看。

### 部署前提与网关配置

**推荐先隔离管理入口。** 管理路径 `/panel/`（含 `/panel/api/`）仅对可信管理员开放，设置非空管理密钥，不向业务调用者开放管理路径。`admin_isolated: true` 是部署者声明，不能代替网络访问控制。质量库含完整出口和历史，须保护目录、备份及访问日志。不要把代理密码、证书私钥、节点令牌或真实配置提交到仓库。

网关启动时，环境变量 `WB_QUALITY_CONFIG` 指向网关进程能读取的只读 JSON **路径**。以下两种配置二选一。容器要在容器内设置路径，保留原 `config.json`、`auths/` 和整个 `data/` 挂载；不要直接用示例覆盖原配置。

#### 国内站点（无需自建）

```json
{"admin_isolated":true,"domestic":true,"profile_version":"domestic-v1","download":true,"daily_mib":30,"daily_echoes":600,"max_mbps":100}
```

只有当网关密钥仅由可信管理员持有时，国内模式也可明确用 `"trust_gateway_key":true` **替换** `"admin_isolated":true`，两者不能同时设置。仍需非空密钥，不改变原登录和聊天鉴权。此选择不提供网络隔离：持有聊天密钥者也能操作面板、查看完整出口和发起检测。请使用 HTTPS 或 SSH 隧道访问，密钥若要分发给业务调用者，须先隔离管理入口。自建模式不允许此项。

- 快速：独立连接，向 `https://www.baidu.com/favicon.ico` 发 5 次 HEAD，相邻请求间隔至少 400 ms，统计成功数、收到响应头的耗时中位数和波动（MAD）。这包括代理连接和 TLS 开销，不是 ICMP 延迟，不能推断 WorkBuddy 的实际首字时间。异常页面或拒绝响应会提前停止，不跟随重定向，不改用其他线路。
- 百度可用时另向 `https://myip.ipip.net/` 查询一次出口。IPIP 的归属文字只作参考，不算百度请求，不证明其他站点使用同一出口。一次观察不做固定出口变化判断。无需上传账号、聊天内容、代理认证或审批令牌；公共站点会看到相应的代理出口 IP。
- 手动完整：从腾讯云上海 COS 的 `coscli-linux-amd64` 公共资源只读前 2 MiB，请求 `Range: bytes=0-2097151`，校验 206、范围、长度及实际字节，不保存或执行。速率按收到响应头后的正文传输计算；下载失败、受限或时间过短不计速度分。站点或 CDN 可能变化，国内站点不保证物理落点。
- 不与 `nodes` 混配。一次只测 1 条线路；每条预留 6 次轻量请求，手动完整另预留 2 MiB。默认每日 600 次、30 MiB，最高 1,200 次、60 MiB；`daily_mib: 0` 禁止下载。监控默认关闭，仅在有站点使用许可时启用；仅支持间隔至少 60 分钟的快速抽检，不能自动下载。公共资源不是有可用性承诺的测速专线，高频检测请用自建模式。
- 可选实测：只在获准主机上，用私有的隔离 `proxies.json` 副本（仅两个授权槽，不含账号、绑定、探测记录或操作）设置 `WB_QUALITY_CN_SLOTS`，单次设置 `WB_QUALITY_CN_ACCEPTANCE=1`，运行 `go test ./internal/proxyquality -run '^TestQualityDomesticAuthorized$' -count=1 -v`。快速 A、完整 A/B 共 18 次轻量请求、4 MiB 下载；结束后撤销临时配置。不要把线上库直接传给测试。

#### 自建节点（可选）

下列域名不可用于实测，替换成已批准的独立节点。密钥文件与授权 MMDB 由部署端单独挂载。

```json
{
  "admin_isolated": true,
  "profile_version": "regions-v1",
  "nodes": [
    {"id":"a","region":"region-a","origin":"https://a.example.invalid","token_file":"/run/quality/a.token"},
    {"id":"b","region":"region-b","origin":"https://b.example.invalid","token_file":"/run/quality/b.token"},
    {"id":"c","region":"region-c","origin":"https://c.example.invalid","token_file":"/run/quality/c.token"}
  ],
  "download": true,
  "daily_mib": 500,
  "daily_echoes": 5000,
  "max_mbps": 100,
  "city_db": "/run/quality/geo/City.mmdb",
  "asn_db": "/run/quality/geo/ASN.mmdb"
}
```

- 可登记 1–3 个不同地区、不同主机的 HTTPS 443 源站。第一项为初始主节点；不足三地不能深度检测。节点、口径变化时更换 `profile_version` 并重启，重新确认监控设置。节点令牌、证书和库文件更新后也须重启相应进程。`isp_db` 可选；无库时省略对应字段，已指定但不可读、类型或日期不合法会使质量服务启动失败。
- 不设置环境变量则不创建质量库、不主动检测。缺少管理密钥、部署声明或启动依赖不可用时，原网关继续提供服务。`GET /panel/api/proxy-quality/overview` 查看实际能力及节点状态。浏览器不能指定目标 URL 或凭据。
- 每日按 UTC 自然日结算，自建模式默认 500 MiB 下载正文、5,000 次回显，网络开销另计。创建时原子预留，发起下载前转为已占用，断流仍按文件计费，未发起则释放，实收另列。部署 `daily_mib: 0` 禁止下载。自建模式全局最多 5 槽、2 下载，自动最多 2 槽、1 下载。网关 `max_mbps` 为所有检测下载的共享读取上限。不要把它当成整机带宽保证。
- 自建模式定时监控默认关闭。手动选择目标、间隔（5–1,440 分钟）及可选每日 UTC 整点综合抽检，保存前核对预算。错过不补测，冲突不强占；故障、恢复、固定出口变化和到期只在面板提醒，不自动下线、改绑或分级。
- 单实例独占 `state.json` 同目录的 `proxy_quality.db`（通常 `./data/proxy_quality.db`）。单槽综合/深度共 100 份、快速另 100 份，最长 30 天；任务及幂等记录 24 h，预算 7 天，提醒 30 天，业务分钟桶 25 h。存储故障时暂停检测，检查权限、磁盘及备份，不要删库重置额度。

### 独立检测节点

在源码根目录执行 `go build -trimpath -o quality-node ./cmd/quality-node`。每地独立运行，不替换网关入口。节点进程的 `WB_QUALITY_CONFIG` 指向**另一份**节点专用只读文件，示例如下：

```json
{
  "node_id":"a", "region":"region-a", "listen":":443",
  "cert_file":"/run/node/fullchain.pem", "key_file":"/run/node/key.pem",
  "token_file":"/run/node/a.token", "max_concurrent":5, "max_mbps":100,
  "download_mib":[2,3], "daily_bytes":524288000, "emit_receipts":false
}
```

每地配置不同的 ID、地区、可信证书和可独立撤销的测试专用令牌，与网关对应项一致。用最小权限账号运行，按平台授予必要的监听权限。必须保留真实 TCP 来源；不要接改写来源的 CDN、HTTP 反代或信任转发头。服务仅接受经认证的固定回显和下载请求。避免记录访问 IP、请求头及查询串。设置正的 `daily_bytes`；节点按进程维护每日下载额度，重启会重置，不替代网关持久账本，严格上限应另设外部流量约束。

### 真实验收与撤销

真实验收与生产服务进程分离。只在获准主机、时段、流量和两条健康代理均已核实后操作，不用生产账号或在线归属查询。临时文件置于私有目录，限制读取权限。`WB_QUALITY_TEST_SLOTS` 指向仅含 `not_before`、`not_after`（RFC3339）和 `slots` 数组的 JSON。两项各含 `slot`（启用状态、协议、主机、端口及必要认证，与 `egress.Slot` 对应）及 `expected_ip`（事先取得的独立出口证明）。不要把运行中的代理整库直接作为测试文件。至少预留 5 分钟，不跨 UTC 零点。

1. 三地临时开启 `emit_receipts` 并单独收集受保护的接收记录。测试进程私有环境设置网关注册表和测试槽的两个文件路径，仅本次设置 `WB_QUALITY_ACCEPTANCE=1`。在源码根执行 `go test ./internal/proxyquality -run '^TestQualityAuthorizedPath$' -count=1 -v`。无 opt-in 或缺路径为 **SKIP**，不算通过。
2. A、B 各综合一次，A 再深度一次。接收端逐项对照客户端 `node`、`receipt`、`stage` 和实收字节：主节点 15 次回显、3 × 2 MiB；另两地各 5 次回显、1 × 3 MiB。共 30 项唯一记录、12 MiB 正文。接收端关联码包含实际观测来源，不能只看客户端 PASS。缺记录、出口不符、缺真实授权库或无回滚演练均不能作为正式验收。
3. 验收后关收据、撤销临时凭据与挂载，清理临时测试文件，按授权周期清理接收记录。停用质量检测时先关闭监控、取消在途，再移除网关质量环境变量与挂载，重启目标实例。保留独立库，撤销节点访问并停止节点服务。

### 原地升级及回滚

升级前确认版本、镜像、命令、挂载、管理隔离、可用空间及运行属主。先停止目标写入并等待请求结束，冷备 `config.json`、`auths/`、完整 `data/`、运行清单和旧制品，隔离恢复验证后再换应用镜像或二进制。单文件热复制正在写的 bbolt 不是可用备份。只更新目标服务，不重装、不初始化代理池。升级后对照代理版本、绑定、分级阈值、账号、积分策略和既有业务。异常先停新检测，必要时仅切回兼容现有槽协议、绑定和分级的上一制品；不整库覆盖上线后新增的数据。

## v1.15.7 代理分级（可选）

`POST /panel/api/proxies` 与 `PATCH /panel/api/proxies/{id}` 支持 `speed_tier`：`high` / `low`。新建省略默认 `low`，修改省略保留原值；旧槽空值按低速处理。仅改等级不重置探测、连接代际或绑定。`GET /panel/api/proxies` 返回槽等级与 `high_speed_ready`（CN 和 Global 各域当前可用的高速账号数，不保证特定模型可用）。

先标记、绑定并核实目标域高速容量，再在面板配置启用：

```json
{"pool":{"proxy_speed_routing":true,"proxy_large_body_kib":256}}
```

默认关闭。阈值为正整数，按客户端完整请求体字节数（1 KiB = 1024 字节，改写和出站压缩前）计算，不是上传上限。含图或超过阈值的聊天请求（包括流式、定址）只能走高速代理或直连账号；历史图片也计入。显式直连和未绑定的默认直连均算高速，不改变绑定状态；代理故障不会回退直连。无图小包仍可按原策略选中高、低速或原本直连的账号。已有低速粘性不能绕过限制；满足条件的成功账号成为会话绑定。没有可用高速账号返回 503，不自动换槽；直接指定低速账号返回 503。对已放行的流、探测、登录、签到、余额查询无影响。关闭分级恢复旧路由，关闭后不再保证图片和大包只走高速。

开发候选基于 Panel `d66384d9e3d69655f799d7d8f2e5fba1946e00ab`，不包含版本升级。
开发与发布验收证据见 `proxy-acceptance.md`。2026-10-11已获批准发布空配置，未自动绑定账号；真实代理启用后再做出口验收。

## 使用边界

- HTTP/HTTPS/SOCKS5/SOCKS5H 代理槽、账号固定绑定；没有自动轮换或代理发现。
- `socks5` 与 `socks5h` 都由代理端解析目标域名；只在本地解析并校验代理入口地址。
  SOCKS 用户名/密码各最多255字节，有密码时必须提供用户名；设置凭据时要求用户名密码认证，
  不接受代理服务降级选择匿名方法。协议切换不会将 HTTP 端口转换成 SOCKS 服务。
- 只覆盖常驻 Panel 的聊天、刷新、目录、维护和服务端 OAuth 请求。
  `cmd/login`、`cmd/signin`、`cmd/credit` 及独立 Python/shell 脚本保持延期。
  **绑定账号之后只通过常驻服务维护，旧 CLI/脚本不会继承绑定。**
- 未分配与显式直连是两种管理状态；两者均直连，但批量分配只处理未分配。
  已绑定、显式直连、disabled/paused 账号不会被批量分配改动。
- 槽 ID 不回收。禁用槽保留绑定，删除账号保留孤立绑定。重新导入 UID 沿用绑定。
- 槽不同不代表公网 IP 不同；已知同 IP 的槽共享 WAF 保护窗。
  检测成功不是账号可用或账户限制已解除的证据。

## 配置与秘密保护

`proxies.json` 位于 `state_file` 的同目录，与旧 state/Redis schema 分开。
生产预期路径为 `/opt/workbuddy2api-panel/data/proxies.json`（容器 `/app/data/proxies.json`）。
它含代理用户名/密码，应为0600，目录归运行用户10001所有；使用整个 data 目录挂载，
不要单文件挂载代理文件，否则会破坏同目录原子替换。

管理界面只返回 `has_password`。密码输入仅写入，留空编辑保留原密码，
`clear_password:true` 显式清除；不放进浏览器 localStorage，不回填进 HTML。
新管理接口要求非空 API key；通过 HTTPS/受控管理网络使用。
分享业务 API key 的部署在发布前必须另行隔离管理入口。
浏览器写入校验 Origin，脚本可使用无 Origin 的 Bearer 请求。

默认禁止私网代理地址。确需局域网代理时，在启动配置中显式允许网段，例如：

```json
{"egress":{"allowed_proxy_cidrs":["192.168.50.0/24"]}}
```

该配置需重启；metadata/link-local/多播地址始终拦截，DNS在实际拨号时复核。
Docker的127.0.0.1指容器本身，宿主代理需要配置容器可达地址。
显式 direct 不读取 HTTP_PROXY/HTTPS_PROXY 环境变量；原本依赖环境代理的部署
应迁移为明确的槽/绑定配置后再采用候选。

## 操作顺序

1. 添加槽后可手动执行「原连通诊断」。`egress.probe_mode` 默认 `workbuddy`：
   按绑定账号的 realm 检查对应站点，收到 HTTP 响应即说明可达，不代表账号可用；
   ipify 出口仅为信息项。仅 `legacy` 以固定 HTTPS ipify 请求成功作为闸门。
   诊断失败本身不阻止业务尝试，明文 HTTP 出口不改变已验证的 WAF 分组。
   以上旧诊断与 v1.15.8 独立质量检测互不调用。
2. 单账号选择槽，或预览批量分配后确认。任何 revision 冲突先刷新/重预览，
   不在后台强行覆盖他人的编辑。
3. 修改配置只影响后续请求；已有 SSE 流可正常完成。禁用/缺失/真实连接故障/WAF窗
   阻断后续出站，故障不直连、不借用其他代理。公共检测地址失败仅显示“检测异常”，
   不以检测站点是否可达替代实际业务目标的连接结果。
4. 真实代理故障仅暂停该槽15秒；到期后新请求自动获准尝试**原绑定代理**，
   不要求手动检测解锁，不重放已失败请求，不换槽或回退直连。仍失败则重新冷却15秒。
   手动检测成功可提前结束故障冷却；测试和故障冷却到期均不会清除 WAF、
   槽停用/缺失、凭据提交pending或账号自身冷却。
   失败检测保留上次成功 IP/成功时间并标记陈旧，最近尝试时间单独显示。
   若本次HTTP成功但HTTPS失败，显示本次HTTP IP，并保留此前完整成功时间与已验证路由IP。
   失败、超过15分钟和代际变化分别提示，不将普通失败误报成代际变化。
5. 删除槽前显式处理绑定并取消使用它的 OAuth 会话。
   孤立绑定需操作者确认清理，服务不会自动清理。

## OAuth

发起前选择服务端代理；state/token/account及首次注册/余额使用固定槽/代际。
浏览器打开的官方授权网页仍使用**浏览器自己的网络**，不自动改系统或浏览器代理。
中途改槽、禁用或网络终态失败停止会话，重新发起；同state轮询单飞，完成结果缓存。
新UID先持久化绑定，再写凭证，再入池，避免崩溃重启后当成未分配直连。
已有UID选择不同出口需明确 `confirm_rebind=true`；未确认保留旧凭证/绑定。
凭证写失败保留孤立绑定，便于人工恢复。重新登录保留原账号对象/文件路径及
设备标识；运行时 credential epoch 阻止旧刷新响应覆盖新token，不改变凭证JSON schema。
绑定提交同时写入持久 `pending_accounts` 保护：已有UID也在凭据提交窗口停止选号和维护。
凭据写入或最终路由提交失败时保护跨重启保留；修复写入条件后，重新发起同一出口的
OAuth完成凭据提交即可解除，手动改绑或出口检测不会偷偷解除保护。

## 管理 API

均在 `/panel/api`，Bearer鉴权：

| 操作 | 方法/路径 | 主要字段 |
|---|---|---|
| 列表 | GET `proxies` | revision、脱敏slots、accounts路由/孤立状态 |
| 创建 | POST `proxies` | revision、name、scheme、host、port、username、password、operation_id |
| 编辑 | PATCH `proxies/{id}` | revision、变更字段、clear_password |
| 删除 | DELETE `proxies/{id}` | revision；绑定或OAuth在用409 |
| 绑定 | PUT `accounts/{uid}/proxy` | revision、slot_id；空字符串显式直连 |
| 孤立清理 | DELETE `accounts/{uid}/proxy` | revision、confirm:true；账号仍在池中409 |
| 批量预览 | POST `proxies/assign` | preview:true、expected_revision、realm、uids |
| 批量确认 | POST `proxies/assign` | expected_revision、assignments、operation_id |
| 出口检测 | POST `proxies/{id}/test` | `{}` 或 generation |
| OAuth发起 | POST `login/start` | realm、proxy_slot_id、confirm_rebind |
| OAuth轮询 | GET `login/poll` | state；显式确认时confirm_rebind=true |
| OAuth取消 | POST `login/cancel` | state |

创建/批量确认的 operation_id 重试结果跨重启保留；同ID异请求409。
代理错误使用稳定code，不把407/代理TLS故障算作账号失效。
已发送或结果未知的POST不自动重放；普通确定上游5xx的聊天策略保持旧语义。

## 文件一致性与恢复

存储CAS串行、临时文件fsync、同目录rename，成功后发布不可变快照。
已有文件损坏/权限异常停止启动，运行中提交前写失败保留旧配置。
rename是提交点；提交后的目录fsync为best-effort，其失败不制造磁盘/内存revision
分裂，但断电持久性依赖文件系统。候选按单常驻进程写入，禁止多个进程共享写文件。

发布前停止目标流量并等待在途请求，停止该Panel的scheduler写入后做一致性备份：
auths、data、config.json、Compose、旧镜像引用与权限属主。先在隔离目录验证恢复。
不操作同机NewAPI/Sub2API/9Router，不把生产凭据复制到测试环境。

**旧1.13.0忽略代理绑定，回滚后禁止直接接流量。** 优先回滚支持代理的候选；
若只能回原版，保持Panel停止/入口隔离，待明确选择direct或停止相关账号业务和维护。
回滚优先只换制品；保留发布后最新token、冷却、用量、任务、日志、proxies.json，
不要整份旧auths/data覆盖回来。

## SOCKS 增量版本回滚

增量版本继续使用 schema_version=1，并为检测增加可选诊断字段、`verified_ip`。
2026-10-11首个代理版本只接受HTTP/HTTPS：有SOCKS槽时，即使未绑定账号，也会在加载时拒绝该配置。
回滚前检查所有槽的scheme；优先选择支持SOCKS的前一制品，或在明确批准后处理相关槽/绑定，
始终保留最新token和业务数据。不得直接套用首版“空绑定即可回滚”的判断。
