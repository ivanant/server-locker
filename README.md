# server-locker

把本机公网 IP 自动写入阿里云安全组，只放行配置中的 TCP 端口。

当前版本：`1.0.0`

## 行为

每次启动或刷新时，对每个安全组按顺序执行：

1. 删除所有 `server-locker` 规则中创建时间超过 12 小时的（包括本机自己的，删完会补回来）；
2. 本机在当前 IP + 配置端口上已有的规则保持不动，不重复新增；
3. 本机在其它 IP（或已从配置里移除的端口）上的规则删掉，再为当前 IP 新增，备注写成 `server-locker:<主机名>`；
4. 旧格式 `server-locker:v1:...` 规则如果占着当前 IP + 端口，先删掉再新增，否则阿里云会以“重复”拒绝新增；
5. 退出时（Ctrl+C、关闭终端、界面里按 `q`）删除本机器的规则。

同一个 IP 下本机规则不会反复增删；只有 IP 变化或规则超过 12 小时才会重建。本机规则超过 12 小时的轮换和旧格式替换会有极短空档，删完立即补。

替换旧格式规则后，阿里云删除有几秒缓存，紧接着新增可能仍被判定为重复，程序会在 0.5～3 秒内重试；仍然失败时本轮报错并在 30 秒后自动重试，不会静默跳过。

## 退出清理是尽力而为

- Windows 关闭终端时，Go 运行时把 `CTRL_CLOSE_EVENT` 变成 `SIGTERM`，程序有约 5 秒清理时间，超时会被系统强杀。
- macOS / Linux 关闭终端（包括 SSH 断开）会向前台进程组发送 `SIGHUP`，程序捕获后清理；系统不会像 Windows 那样限时。
- 强制退出、任务管理器强杀、`kill -9`、断电不会触发清理；这类规则会在下次运行或超过 12 小时后被清掉。
- `--once` 只同步一次，不做退出清理。

## 运行时不留本地数据

程序不创建 `state.json`、不写日志文件、不写锁文件，也不要求目录写权限。机器名称、当前 IP、下次刷新时间都只保存在内存中，进程退出即丢失。

因此去掉了跨进程的 `status` 和 `cleanup` 命令；需要查看状态时看运行中的终端，或者使用只读的 `doctor`。

终端界面使用 Bubble Tea inline 模式，默认三行。错误不再逐条滚动打印，而是保存为最近错误；按 `e` 展开或收起错误详情：

```text
[18:02:13] 解锁成功 | 下次刷新 18:32:13
18:24  [########################----------------]
r 刷新   e 错误详情   q 退出
```

## 配置

`config.json` 不提交到仓库，构建时嵌入二进制。模板见根目录
[`config-default.json`](config-default.json)。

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
        "security_group_id": "sg-****************"
      }
    ]
  },
  "ports": [22, 3900, 3389],
  "refresh_minutes": 30
}
```

- 机器名称不可配置，固定取本机主机名（`os.Hostname()`）。
- 规则备注格式为 `server-locker:<主机名>`，例如 `server-locker:ivan-pc`；旧版本写入的 `server-locker:v1:<时间戳>:<设备 ID>` 仍会被识别并在 12 小时后清理。
- 旧格式规则如果正占着当前 IP + 端口，会先删掉再新增（不到一秒的空档），所以下一轮就会换成 `server-locker:<主机名>`；其他 IP 的旧格式规则仍按 12 小时过期。
- `targets` 至少一个，支持多区域、多安全组。
- 每个目标使用 `security_group_name` 或 `security_group_id`；两者同时存在时 ID 优先。
- 安全组名必须在区域内唯一，重名时请改用 ID。
- 每个区域自动使用 `ecs.<region_id>.aliyuncs.com` 接入点，例如 `cn-guangzhou` 使用 `ecs.cn-guangzhou.aliyuncs.com`。
- `ports` 必填，1～20 个，范围 1～65535，不能重复。
- `refresh_minutes` 默认 30。
- 配置里的 AK/SK 会被编进二进制，只发给可信同事，并使用最小权限 RAM 用户。

## 构建

Windows 下直接运行，不需要参数：

```bat
scripts\build.bat
```

脚本会自动检测根目录 `config.json`：

- 存在：嵌入配置，构建可分发版本；
- 不存在：使用 `config-default.json`，构建开发版本。

要强制“必须有配置”，加 `-Release`：

```bat
scripts\build.bat -Release
```

直接调用 PowerShell：

```powershell
powershell -NoProfile -ExecutionPolicy Bypass -File .\scripts\build.ps1
```

Linux/macOS：

```bash
./scripts/build.sh
```

强制发布构建：

```bash
RELEASE=1 ./scripts/build.sh
```

默认输出三平台：

```text
dist/server-locker_windows_amd64.exe
dist/server-locker_macos_arm64
dist/server-locker_linux_amd64
```

macOS 还会额外打一个分发包：

```text
dist/server-locker-macos-arm64.tar.gz
```

解压出来 `server-locker_macos_arm64` 已是 `0755`，接收方双击即可运行，不需要 `chmod`。Windows 上打包时脚本会重写 tar 头里的权限位（Windows 文件系统没有 Unix 执行位）；在 macOS/Linux 上构建则由 `tar` 直接保留真实权限。

不构建 macOS amd64，也不构建 Linux ARM。

Windows 运行：

```powershell
.\dist\server-locker_windows_amd64.exe
```

发布构建必须存在本地 `config.json`。普通开发构建没有配置时，会使用占位模板，启动后会提示配置错误。

也可以直接交叉编译：

```bash
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -o dist/server-locker_windows_amd64.exe ./cmd/server-locker
CGO_ENABLED=0 GOOS=darwin  GOARCH=arm64 go build -trimpath -o dist/server-locker_macos_arm64 ./cmd/server-locker
CGO_ENABLED=0 GOOS=linux   GOARCH=amd64 go build -trimpath -o dist/server-locker_linux_amd64 ./cmd/server-locker
```

## 命令

```text
server-locker                  启动并自动刷新
server-locker run              前台运行
server-locker doctor           只读体检
server-locker config           打印生效配置（密钥脱敏）
server-locker version          版本
```

`run` 支持：

```text
--config <path>       外部配置（开发/排障）
--interval <duration> 测试用刷新间隔，最小 1m
--once                只同步一次（退出不清理规则）
--no-color            禁用颜色
--json                JSON Lines 输出，关闭 Bubble Tea
--verbose             额外日志
```

## 阿里云 RAM 权限

建议专用 RAM 用户，只授权目标安全组：

```json
{
  "Version": "1",
  "Statement": [
    {
      "Effect": "Allow",
      "Action": ["ecs:DescribeSecurityGroups"],
      "Resource": ["*"]
    },
    {
      "Effect": "Allow",
      "Action": [
        "ecs:DescribeSecurityGroupAttribute",
        "ecs:AuthorizeSecurityGroup",
        "ecs:RevokeSecurityGroup"
      ],
      "Resource": ["acs:ecs:*:*:securitygroup/sg-xxxxxxxx"]
    }
  ]
}
```

如果配置全部使用 `security_group_id`，可以去掉 `DescribeSecurityGroups` 权限。

注意：

- 使用 `security_group_name` 时，必须允许 `ecs:DescribeSecurityGroups`，且资源为 `*`。只给安全组规则权限是不够的。
- 如果返回 `Forbidden.RAM` 且 `AuthAction` 是 `ecs:DescribeSecurityGroups`，就是这条权限缺失，不是区域或 endpoint 问题。
- 不想给列表权限时，把配置里的 `security_group_name` 改成 `security_group_id` 即可，程序不会调用 `DescribeSecurityGroups`。

## 平台与签名

- **Windows**：单 exe，无需 WebView2。未签名时可能出现 SmartScreen 提示；正式分发可购买 Authenticode 证书。
- **macOS**：ad-hoc 签名可本机运行；通过网络分发给同事时可能被 Gatekeeper 拦截，需要手动放行。要双击无提示，需要 Apple Developer Program 的 Developer ID + 公证。
- **Linux**：单二进制，无代码签名要求；建议静态编译。

## 开发

```bash
go test ./...
go vet ./...
```

需要 Go 1.26+。依赖：

- Alibaba Cloud ECS SDK
- Bubble Tea + Lip Gloss
- `golang.org/x/term`

## 已知限制

- 强杀、断电不触发退出清理；残留规则会在下次运行或超过 12 小时后被删掉。
- 退出清理只在本次进程至少成功同步过一个安全组后才执行，启动失败不会清空上一轮留下的规则。
- 不持久化状态，所以没有跨进程的 `status` / `cleanup`；机器名称固定取主机名，启动时解析。
- 没有单实例锁，不要同时运行多个实例。
- 12 小时清理范围是**所有** `server-locker` 规则，包括其他同事创建的旧规则。某台机器若连续运行超过 12 小时，它的规则会被别人的刷新删掉，并在它下一次刷新时补回，这期间该端口不可用。
- 人工规则和其他程序创建的规则不会被删除。
- **同名会互删**：两台机器主机名相同时，会把对方的规则当成“本机旧规则”删掉。主机名由操作系统保证通常唯一，但改过名的机器要留意。
- 安全组规则数量受阿里云配额限制，建议保持 12 小时清理开启。
- 只支持 IPv4。
