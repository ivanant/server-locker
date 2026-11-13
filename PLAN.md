# server-locker CLI 实施计划

> 版本：1.0.0（发布前不递增）
> 状态：已确定使用 CLI + Bubble Tea inline，替代原 Wails 桌面界面
>
> 实现更新：v1.0.0 运行时不落盘，已移除 `state.json`、文件日志、单实例锁以及 `status` / `cleanup` 命令。下方涉及这些的历史设计以 README 和当前代码为准。
>
> 现行行为（以此为准）：规则备注为 `server-locker:<机器名称>`；启动/刷新先删除所有受管规则中创建超过 **12 小时**的（本机规则除外），再为当前 IP 新增规则，然后删除**本机名称**下的旧规则；退出（`q`、Ctrl+C、关闭终端、SIGHUP/SIGTERM）时删除本机规则。下文出现的 “24 小时”“退出不删除任何规则”“device_id / state.json” 均为已过时的初版设计。
> 目标：Windows / macOS / Linux 单文件命令行工具，自动把本机公网 IP 写入阿里云安全组，仅放行配置中的 TCP 端口（模板默认 22、3900、3389）

## 1. 目标与范围

### 1.1 必须实现

- 读取配置，获取本机公网 IP，并写入阿里云安全组入方向规则。
- 按配置的 `ports` 列表维护规则，模板默认 TCP `22/22`、`3900/3900`、`3389/3389`，来源为本机公网 IP `/32`。
- 每 30 分钟自动刷新；用户可以在终端手动刷新。
- 每次启动/刷新，先为当前 IP 的每个配置端口新增一条规则。
- 新增成功后，对相同 IP + 相同端口的受管规则去重，只保留最新一条。
- 去重后，删除所有 `server-locker` 规则中创建超过 24 小时的规则，但保留本次刚新增的当前 IP 规则。
- 正常退出时不删除任何安全组规则，避免误删同事正在使用的规则。
- 配置支持多个区域、多个安全组，通过安全组名定位。
- 只删除本工具创建的规则，不误删人工规则。
- 配置嵌入二进制，发布时只需要发一个可执行文件。
- Windows、macOS、Linux 三平台，版本统一 `1.0.0`。

### 1.2 第一版不做

- GUI、Wails、WebView2、WebKitGTK、系统托盘。
- 腾讯云、华为云、AWS 等其他云厂商（保留 Provider 接口）。
- IPv6。
- 多阿里云账号（所有目标共用一个 AK）。
- 开机自启、Windows 服务、launchd、systemd。
- 图形化配置编辑器。
- 自动更新。

## 2. 为什么改用 CLI

- 去掉 Wails 后，不再依赖 CGO、WebView2 Runtime、GTK/WebKitGTK。
- `CGO_ENABLED=0` 可生成静态单文件，三平台可交叉编译。
- 不再需要 `.app`、`.dmg`、AppImage、Info.plist、应用图标。
- 不需要 Node/npm。
- Linux 基本没有签名问题；Windows/macOS 的签名变成“可选优化”，不再是桌面 App 的硬门槛。
- 代价：终端交互、同事需要会开终端。

## 3. 命令设计

```text
server-locker                  # 等价于 run，方便双击/直接运行
server-locker run              # 前台运行，自动刷新
server-locker status           # 查看运行状态、当前 IP、下次刷新
server-locker cleanup          # 手动清理本机当前/上次 IP 的规则（不做 24h 清理）
server-locker doctor           # 配置、AK、安全组名、公网 IP 的只读体检
server-locker config           # 打印生效配置（AK/SK 脱敏）
server-locker version          # 版本 1.0.0
server-locker help             # 帮助
```

### 3.1 run 参数

| 参数 | 说明 |
|---|---|
| `--config <path>` | 使用外部配置，仅开发/排障；默认用嵌入配置 |
| `--interval <duration>` | 开发测试用，默认 30m；正式环境不建议修改 |
| `--once` | 只执行一次同步，不进入 30 分钟循环；测试用 |
| `--no-color` | 禁用 ANSI 颜色 |
| `--json` | 按 JSON Lines 输出状态，适合脚本/日志采集 |
| `--verbose` | 输出每次 API 请求摘要（不含密钥） |
| `--log-file <path>` | 额外写日志文件 |

### 3.2 交互命令

`run` 在前台运行时，使用 Bubble Tea 的键盘事件，单键生效：

| 输入 | 动作 |
|---|---|
| `r` | 立即刷新，成功后倒计时重置 |
| `q` | 正常退出，保留所有安全组规则 |
| Ctrl+C | 等价于 `q`，退出但不删除规则 |

Bubble Tea 负责 raw mode、按键解析和退出时恢复终端；业务代码不直接读标准输入。详细状态用 `server-locker status` 查看，不占用主界面。

## 4. 终端界面

### 4.1 输出布局

采用固定三行底部状态区；常规进度（正在解锁、公网 IP、新增/清理数量）不再打印，只有失败信息会落在上方：

```text
[18:02:13] 解锁成功 | 下次刷新 18:32:13
18:24  [########################----------------]
r 刷新   q 退出
```

- 状态区固定三行，每秒原地刷新，不刷屏。
- 详细目标、清理数量、IP 只写 `--verbose` 的结构化日志，不塞进状态行，也不打印到终端。
- 失败时打印一行错误（例如 `gz-prod：同步失败：...`），状态行同时变红。
- 所有终端写入集中在一个 renderer goroutine，避免日志和倒计时交错。
- Bubble Tea 只在 TTY 下启用 inline 渲染；管道/CI 下退化为普通事件输出。
- 终端过窄时保留最少信息，优先不换行。

### 4.2 状态文案

成功：

```text
[18:02:13] 解锁成功 | 下次刷新 18:32:13
18:24  [########################----------------]
r 刷新   q 退出
```

同步中：

```text
[18:02:13] 正在解锁...
r 刷新   q 退出
```

失败：

```text
[18:02:43] 解锁失败：网络超时
18s 后重试
r 重试   q 退出
```

退出：

```text
[18:32:00] 已退出，规则保留
```

### 4.3 倒计时与进度条

- 倒计时基于 `next_refresh_at`，每秒用 `time.Until` 重新计算，不做 `remaining--`。
- 格式为 `mm:ss`，30 分钟时显示 `30:00`，归零后进入刷新状态。
- 进度条 40 格，按**剩余时间比例**填充，满格开始、空格结束。
- 18:24 / 30:00 ≈ 61%，显示约 24 格：
  ```text
  18:24  [########################----------------]
  ```
- 进度条与倒计时同一行，不再显示百分比和多余文字。
- 系统休眠唤醒后，如果 `next_refresh_at` 已过，立即补刷新。

### 4.4 颜色与兼容

- 成功：绿色；同步/重试：黄色；失败：红色；退出：暗色。
- 遵循 `NO_COLOR` 和 `--no-color`。
- 不使用 emoji，避免终端宽度不一致。
- 窄终端将进度条缩到 20 格，状态行保持三行。
- 中文字符宽度不一时，优先保证不换行；必要时截断日志，不截断状态行。

### 4.5 非交互输出

- `--json` 每个事件一行：
  ```json
  {"time":"2026-11-12T18:02:13+08:00","state":"ok","ip":"1.2.3.4","groups":2,"next":"2026-11-12T18:32:13+08:00"}
  ```
- 管道/重定向时关闭 ANSI 和原地刷新。
- 非 TTY 下不输出每秒倒计时，只在状态变化和每 5 分钟输出一条摘要。
- `status` 命令输出详细状态；`status --json` 输出机器可读格式。

### 4.6 退出时的显示

```text
[18:32:00] 收到退出信号
[18:32:00] 已退出，安全组规则保留
```

- 退出不删除任何规则。
- 不执行 24 小时清理。
- 下次启动会继续新增当前 IP 规则、删除同 IP+端口旧规则，并清理所有超过 24 小时的受管规则。

### 4.7 实现方式：Bubble Tea inline

- 使用 `github.com/charmbracelet/bubbletea` 的 **inline 模式**，不调用 `tea.WithAltScreen()`。
- 使用 `github.com/charmbracelet/lipgloss` 做颜色、宽度和截断；不引入 `bubbles`。
- 三行 footer 由 `View()` 返回，Bubble Tea 负责光标移动、清行和重绘，不手写 ANSI 定位。
- 日志用 `tea.Println` 输出到 footer 上方，保留滚动历史。
- 单键 `r` / `q` 由 Bubble Tea 的 `tea.KeyMsg` 处理，不再手写 raw mode。
- 终端尺寸从 `tea.WindowSizeMsg` 获取，不轮询、不依赖 `SIGWINCH`。
- Windows 终端兼容、VT 模式和退出恢复交给 Bubble Tea/termenv。
- 非 TTY 或 `--json` 时不启动 Bubble Tea，走普通事件输出。
- 状态模型：
  ```go
  type model struct {
      width   int
      status  string
      next    time.Time
      retryAt time.Time
      syncing bool
  }
  ```
- `Init` 启动 1 秒 tick 和业务事件监听；`Update` 处理按键、窗口尺寸、状态事件、日志事件；`View` 返回固定三行。
- 业务层只向 channel 发事件，不直接写 stdout。
- 退出时 Bubble Tea 自动恢复终端；业务层不删除规则。
- 固定一个稳定版本，不跟进 beta/v2 API；窗口缩放允许一次轻微残影，优先保证不崩溃、不乱码。

## 5. 配置与嵌入

### 5.1 配置结构

```json
{
  "version": 1,
  "provider": "aliyun",
  "aliyun": {
    "access_key_id": "LTAI****************",
    "access_key_secret": "******************************",
    "targets": [
      {
        "region_id": "cn-hangzhou",
        "security_group_name": "prod-web"
      },
      {
        "region_id": "cn-shanghai",
        "security_group_name": "prod-db"
      }
    ]
  },
  "ports": [22, 3900, 3389],
  "refresh_minutes": 30
}
```

- `targets` 至少一个。
- 每个目标提供 `region_id` 和 `security_group_name`；也支持 `security_group_id`。
- 名称和 ID 同时存在时以 ID 为准，并打印警告。
- 同一区域出现多个同名安全组时直接报错，要求改用 ID。
- `ports` 必填，不能为空；代码不硬编码端口，全部以配置为准。
- `ports` 是全局配置，对所有 `targets` 生效。
- 模板默认 `[22, 3900, 3389]`，用户可增删端口。
- 校验：端口数量 1～20，范围 1～65535，不能重复。
- `refresh_minutes` 默认 30，仅开发测试可调。

### 5.2 嵌入方式

- `config.json` 在本地，加入 `.gitignore`，绝不提交。
- `config-default.json` 提交到仓库，作为占位模板。
- 构建脚本在编译前把 `config.json` 复制到 `internal/config/embedded/config.json`，使用 `//go:embed all:embedded` 嵌入，构建后删除临时文件。
- 运行时优先级：
  1. `--config <path>`
  2. 嵌入的 `config.json`
  3. 嵌入的 `config-default.json`（占位符会导致校验失败）
- 发布构建必须存在 `config.json`，否则拒绝出发布版。
- 拿到二进制的人可以提取 AK/SK，因此必须使用只授权目标安全组的专用 RAM 用户，只内部分发。

## 6. 核心流程

### 6.1 启动

1. 解析命令行参数。
2. 加载嵌入配置（或 `--config`）。
3. 校验配置。
4. 获取单实例锁；已有实例则退出并提示 PID。
5. 读取 `state.json`。
6. 解析所有安全组名 → ID。
7. 首次刷新。
8. 进入 30 分钟调度循环。
9. 写入 PID 和最近状态。

### 6.2 刷新（每个目标独立）

1. 获取公网 IP，校验为公网 IPv4。
2. 拉取该安全组全部入方向规则。
3. **先清理过期**：删除所有受管规则中 `CreateTime < now - 12h` 的，包括其他机器的；
   - 本机名称下的规则留到第 5 步统一删，避免本机规则出现空档；
   - 旧格式 `server-locker:v1:<时间戳>:<设备 ID>` 也用描述里的时间戳参与判断；
   - 旧格式规则若占着当前 IP + 配置端口，也在这里删除：阿里云拒绝重复元组，不删就永远无法写入新备注。
4. **再新增**：为当前 IP 的每个配置端口各调用一次 `AuthorizeSecurityGroup`。
   - 描述统一为 `server-locker:<机器名称>`；
   - 阿里云返回重复时复用已存在的最新规则，并保留它不再删除。
   - 如果任一端口新增失败，该目标跳过第 5 步，保留本机旧规则。
5. **删除本机旧规则**：删除描述里机器名称与本机相同的所有规则（旧 IP、旧端口都算），第 4 步复用保留的那条除外。
6. 多目标独立处理；一个目标失败不影响其他目标。

### 6.3 退出

1. 捕获 `q`、Ctrl+C、SIGTERM、SIGHUP；Windows 关闭终端由 Go 运行时转成 SIGTERM。
2. 取消调度器，等待当前刷新结束（如果正在刷新）。
3. 本次进程至少成功同步过一个目标时，删除本机名称下的所有规则。
4. 启动即失败（从未成功写入）时不删除，避免清空上一轮留下的可用规则。
5. `--once` 不做退出清理。
6. 强杀、断电无法清理，残留规则由下次运行或 12 小时过期清理处理。

## 7. 关闭终端与异常退出

退出清理只删本机名称下的规则，因此不会再误删同事正在使用的规则：

- Ctrl+C、`q`、关闭终端：删除本机规则。
- 任务管理器强杀、`kill -9`、拔电：规则保留，下次运行接手，最多 12 小时后被清掉。
- Windows 关闭终端后系统只给几秒清理时间，清理动作有 3 秒超时。
- 同名机器的规则会被互相当成“本机旧规则”，因此主机名必须唯一。

`state.json` 只保留运行所需信息：

```json
{
  "device_id": "a1b2c3d4e5f6",
  "pid": 12345,
  "last_ip": "1.2.3.4",
  "last_success_at": "2026-11-12T18:02:13+08:00",
  "next_refresh_at": "2026-11-12T18:32:13+08:00"
}
```

不再需要 `clean_shutdown` / dirty 状态。

## 8. 阿里云实现

### 8.1 SDK

- `github.com/alibabacloud-go/ecs-20140526/v7`
- `github.com/alibabacloud-go/darabonba-openapi/v2`
- Endpoint：`ecs.aliyuncs.com`，通过 `RegionId` 指定地域。
- 关闭 SDK 调试日志。

### 8.2 API

- 解析安全组名：`DescribeSecurityGroups`
  - `RegionId`
  - `SecurityGroupName`
  - 返回 `SecurityGroupId`
  - 同名多条 → 配置错误
- 查询规则：`DescribeSecurityGroupAttribute`
  - `Direction=ingress`
  - `MaxResults=1000` + `NextToken`
  - 使用 `SecurityGroupRuleId`、`CreateTime`、`Description`、`SourceCidrIp`、`PortRange`、`IpProtocol`、`Policy`、`Priority`
- 添加：`AuthorizeSecurityGroup`
  - `IpProtocol=TCP`
  - `PortRange=<port>/<port>`，端口来自配置
  - `SourceCidrIp=<IP>/32`
  - `Policy=accept`
  - `Priority=1`
  - `Description=server-locker:<机器名称>`
  - `ClientToken` 保证重试幂等
- 删除：`RevokeSecurityGroup`
  - 优先按 `SecurityGroupRuleId` 删除；
  - 没有 ID 时按“协议 + 端口 + 来源 CIDR + 策略 + 优先级”精确删除。

> `ecs-20140526/v7 v7.11.7` 的 `Permission` 模型包含 `CreateTime` 和 `SecurityGroupRuleId`。12 小时判断使用 `CreateTime`；新格式描述不再携带时间戳，字段为空时该规则不参与过期清理（安全优先）。

### 8.3 错误处理

- 如果阿里云实际允许同 IP+同端口重复规则，按正常流程新增后清理本机旧规则。
- 如果返回 `InvalidPermission.Duplicate`：复用已有最新规则，视为该端口已就绪；该规则不参与本轮删除。
- `Throttling`、5xx、超时：最多 3 次指数退避，带抖动。
- AK/SK 错误、权限不足、安全组不存在、名称不唯一：不重试，直接报错。
- 拉取规则失败：该目标不做任何添加/删除。
- 部分端口新增失败：跳过本轮清理，保留旧规则。
- 只删除描述里的机器名称与本机一致的规则；过期清理例外。

## 9. 规则标记与 12 小时清理

### 9.1 标记

```text
server-locker:<机器名称>
```

- `机器名称`：固定取主机名（`os.Hostname()`），不支持配置覆盖；只保留字母、数字、`.`、`_`、`-`，其他字符（含 `:`）替换为 `-`，最长 63 个字符。主机名读取失败时退回随机设备 ID。
- **阿里云没有 `device_id` 这个字段**。它只保存我们写进规则 `Description` 的字符串；`SecurityGroupRuleId` 是阿里云自己的规则 ID，与设备无关。
- 应用通过 `DescribeSecurityGroupAttribute` 读回 `Description`，识别哪些规则是 `server-locker` 创建的，以及属于哪台机器。
- 如果有人在阿里云控制台修改/清空了描述，这条规则就不再被识别为受管规则，不会被自动删除（安全优先）。
- 阿里云 ActionTrail 能记录 `AuthorizeSecurityGroup` / `RevokeSecurityGroup` 的调用者、源 IP、时间和请求 ID，但不会记录本机名称；如果大家共用同一个 AK，ActionTrail 也无法区分具体是哪位同事的电脑。
- 匹配 `^server-locker:(.+)$`；旧格式 `^server-locker:v1:\d+:.+$` 仍识别为受管规则，参与过期清理。
- 不匹配的规则视为人工规则，永不删除。
- 描述不再带时间戳，新旧判断改用阿里云的 `CreateTime`。

### 9.2 清理边界

- 12 小时清理：每轮先删除所有受管规则中 `CreateTime < now - 12h` 的，**包括其他机器创建的**；本机名称下的规则除外。
- 新增：再为当前 IP 的每个配置端口新增一条规则。
- 本机旧规则：新增后删除描述里机器名称与本机相同的所有规则，包括旧 IP、旧端口；复用的重复规则除外。
- 退出：删除本机名称下的所有规则；本次进程从未成功同步时不删。
- 人工规则、其他程序规则不动；其他机器的未过期规则不动。
- 强杀、断电没清理掉的规则，最迟 12 小时后被任意运行中的实例清理，不会永久残留。
- 旧格式规则如果占着当前 IP+端口，会先被删掉再新增（否则阿里云以“元组重复”拒绝新增，备注永远换不过来）；其他 IP 的旧格式规则仍按 12 小时过期。


## 10. 项目结构

```text
cmd/server-locker/main.go       命令入口
internal/
  cli/                          参数解析、run/status/cleanup/doctor
  app/                          调度器、刷新编排、生命周期
  config/                       配置解析、校验、名称解析
    embedded/                   config-default.json + 构建时 config.json
  publicip/                     公网 IP 获取与校验
  provider/                     云厂商接口
    aliyun/                     ECS SDK 适配
  rules/                        规则模型、对账、24h 清理
  state/                        PID、last_ip、单实例锁
  terminal/                     Bubble Tea inline 模型、View、颜色、JSON 输出
  logging/                      文件日志与脱敏
  version/                      1.0.0
scripts/                        配置嵌入、构建、打包
docs/                           使用、构建、macOS 签名、RAM 权限
```

依赖尽量少：

- 阿里云 SDK
- `github.com/charmbracelet/bubbletea`：inline TUI 主框架
- `github.com/charmbracelet/lipgloss`：颜色、宽度、截断
- `golang.org/x/term`：判断 TTY，决定是否启用 Bubble Tea
- 不引入 `bubbles`、tview、go-tui
- 不手写 ANSI 光标控制

## 11. 日志与状态

- 日志目录：
  - Windows：`%LOCALAPPDATA%\server-locker\logs\`
  - macOS：`~/Library/Logs/server-locker/`
  - Linux：`$XDG_STATE_HOME/server-locker/logs/`
- 单文件 5 MB，保留 3 个。
- 记录：启动/退出、IP 变化、每个目标的 API 结果、清理数量、耗时、错误码。
- 不记录 AK/SK、请求头。
- 终端只显示摘要，详细错误写文件；`server-locker status` 查看最近错误。
- `state.json` 和日志文件 Unix 权限 `0600`。

## 12. 测试

### 12.1 单元测试

- 配置：嵌入优先级、`--config`、多目标、重名、非法字段、端口为空/重复/越界。
- IP：各服务响应、超时、私网/回环拒绝、回退。
- 规则标记：合法/非法、时间解析、设备 ID。
- 对账：
  - 已有当前 IP 规则时仍然先新增一条；
  - 新增后相同 IP+端口只保留最新一条；
  - 同端口其他 IP 的规则不参与去重；
  - 当前 IP 的新规则不被 24h 清理删除；
  - 其他 IP、本机/其他设备的 `server-locker` 旧规则 >24h 删除；
  - 人工规则不删；
  - 任一端口新增失败时跳过去重/清理；
  - 多目标独立；
  - 退出不删除任何规则；
  - `InvalidPermission.Duplicate` 回退分支。
- 状态：PID、last_ip、单实例锁互斥。
- Bubble Tea 模型：`View()` 固定三行、宽/窄终端、中文截断、颜色开关；`r/q/Ctrl+C` 按键；`WindowSizeMsg` 更新宽度。
- 非 TTY/`--json` 不启用 Bubble Tea，输出无 ANSI。
- 倒计时：休眠唤醒、时间回拨、next_refresh 已过。

### 12.2 集成测试

- fake Provider 跑完整 run/refresh/exit。
- fake clock 测 24h 边界。
- `httptest` 测 IP 服务。
- 信号/Ctrl+C 退出后规则仍保留。
- `cleanup` 在进程不存在时仍能清理 last_ip。

### 12.3 真机验收

1. 首次启动为配置中的每个端口新增规则。
2. 连续刷新每次都会先新增，再删掉同 IP+端口的旧规则，不累积重复。
3. 同端口其他 IP 的规则在 24 小时内保留；超过 24 小时被清理。
4. 所有 `server-locker` 规则中超过 24 小时的被清理，包括其他设备创建的。
5. 本次新增的当前 IP 规则不被 24h 清理误删。
6. 人工规则不删。
7. 正常退出不删除任何规则。
8. 直接关闭终端后，下次启动继续新增/去重/清理。
9. `cleanup` 可手动清理本机残留。
10. 多区域/多安全组、重名、权限不足、断网、限流均符合预期。
11. 三平台终端显示、窄屏、无颜色、非 TTY 输出正常。

## 13. 构建、签名与发布

### 13.1 构建

```bash
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -ldflags "-s -w" -o dist/server-locker_windows_amd64.exe
CGO_ENABLED=0 GOOS=darwin  GOARCH=arm64 go build -trimpath -ldflags "-s -w" -o dist/server-locker_macos_arm64
CGO_ENABLED=0 GOOS=linux   GOARCH=amd64 go build -trimpath -ldflags "-s -w" -o dist/server-locker_linux_amd64
```

- 只构建 macOS arm64，不构建 macOS amd64。
- 只构建 Linux amd64，不构建 Linux ARM。
- 版本通过 `-X` 注入，统一 `1.0.0`。
- 构建脚本先嵌入 `config.json`，构建后清理临时文件。

### 13.2 签名

- **Windows**：不签可运行，但可能有 SmartScreen 提示；如需正式分发，购买 Authenticode 证书签名。
- **macOS**：本地/ad-hoc 签名免费；分发给同事时可能被 quarantine/Gatekeeper 拦截。要完全无感，仍需要 Apple Developer Program 的 Developer ID + 公证。CLI 也可以公证，但没有 `.app` 的 stapling 流程顺手。
- **Linux**：无代码签名要求，发 tar.gz 即可。

### 13.3 发布物

| 平台 | 产物 |
|---|---|
| Windows x64 | `server-locker_windows_amd64.exe` |
| macOS arm64 | `server-locker_macos_arm64` |
| Linux x64 | `server-locker_linux_amd64` |

- 发布包内嵌配置，不再附带 config.json。
- 含真实配置的二进制只内部分发，不上公共 Release。
- 提供 SHA256。
- CI 构建不含真实配置的测试包；正式包由本地脚本生成。

## 14. 安全清单

- [ ] `config.json` 不提交，构建临时文件构建后删除。
- [ ] 使用只授权目标安全组的 RAM 用户。
- [ ] 日志不含 SK。
- [ ] 只删除描述严格匹配 `server-locker:v1:` 的规则。
- [ ] 去重只处理当前 IP + 相同端口的受管规则，保留最新。
- [ ] 24h 清理删除所有受管规则，保留本次新增的当前 IP 规则。
- [ ] 拉取规则失败绝不删除。
- [ ] 任一端口新增失败时跳过去重/24h 清理。
- [ ] 退出不删除任何规则。
- [ ] 端口完全来自配置，无硬编码。
- [ ] 单实例锁。
- [ ] 配置/状态/日志 Unix `0600`。
- [ ] HTTPS 校验开启，不设置 `InsecureSkipVerify`。
- [ ] 阿里云 SDK 日志关闭。
- [ ] 文档说明：24h 清理会删除其他设备的旧规则；密钥嵌入二进制的风险。

## 15. 里程碑

| 阶段 | 内容 | 预估 |
|---|---|---|
| M0 | 初始化 CLI 工程、配置嵌入、版本、日志、锁 | 0.5 天 |
| M1 | 公网 IP、阿里云 Provider、安全组名解析 | 2 天 |
| M2 | 对账、新增/去重、24h 清理、状态、单测 | 2 天 |
| M3 | CLI 命令、Bubble Tea inline、倒计时、颜色/宽度/JSON | 1.5 天 |
| M4 | 信号处理、cleanup/status/doctor、集成测试 | 1 天 |
| M5 | 三平台构建、文档、真实阿里云验收 | 1.5 天 |
| M6 | 版本冻结 1.0.0，打包发布 | 0.5 天 |

合计约 9 个工作日。

## 16. 验收标准

1. 配置中每个区域/安全组都稳定存在当前 IP 对应的、配置端口列表中的受管规则。
2. 每次刷新都会先新增，再删除同 IP+端口的旧规则，最终只保留最新一条。
3. 同端口其他 IP 的规则不受去重影响；超过 24 小时后被清理。
4. 所有 `server-locker` 规则中超过 24 小时的被清理，包括其他设备创建的。
5. 本次新增的当前 IP 规则不被 24h 清理误删；人工规则零误删。
6. 正常退出不删除任何规则，也不执行 24h 清理。
7. 直接关闭终端后规则保留；下次启动继续新增/去重/清理。
8. `cleanup` 可在进程不存在时清理本机残留。
9. 端口完全由配置驱动，修改 `ports` 后按新列表增删规则。
10. 终端底部状态行倒计时准确，宽度不足时不破坏布局。
11. 非 TTY/`--json` 输出不包含 ANSI 控制符。
12. Windows x64、macOS arm64、Linux x64 均可直接运行。
13. 版本统一 `1.0.0`。

## 17. 待确认问题

1. **软件显示名称**：`server-locker`、`Server Locker`，还是中文名？
2. **Linux 目标发行版**：Ubuntu 22.04 / 24.04 / Debian 12，是否需要 `.deb`？
3. **Windows/macOS 是否购买代码签名证书？** CLI 下可以不买，但会有 SmartScreen/Gatekeeper 提示。
4. **默认无参数是否直接 `run`**？推荐是，方便双击 exe 直接运行。
