# Server Bench

在 Windows 上发压，用同一套测试数据和负载分别测试 Mac mini 与 Android 平板。浏览器面板支持实时曲线、历史报告，以及相同场景和档位的设备对比。

| 场景 | 负载方式 | 测量内容 |
| --- | --- | --- |
| Go HTTP | k6 固定到达率，默认请求 `GET /http` | RPS、P95/P99、失败率、未启动迭代 |
| PostgreSQL 点查 | pgbench 固定并发，随机主键查询 | TPS、事务 P95/P99、失败率 |
| PostgreSQL 读写 | pgbench 固定并发，事务内递增随机行的版本 | TPS、事务 P95/P99、失败率 |
| Go + PostgreSQL | k6 固定到达率，默认 80% 查询和 20% 更新 | RPS、P95/P99、失败率、Go 连接池和 PostgreSQL 锁等待 |

## 首次安装与测试

从同一版本的 Release 下载三个平台的包。先在 Windows 运行 `ipconfig`，记下正在使用的网卡的 IPv4，再部署 Mac mini 和 Android，最后回到 Windows 发压。下面用 `192.168.1.10` 作为 Windows 的示例 IP。

| 平台 | 下载文件 | 用途 |
| --- | --- | --- |
| Windows x64 | `windows-amd64.zip` | 发压、查看实时指标和对比结果 |
| macOS（Apple Silicon / Intel） | `macos.zip` | 运行 Go 示例服务和 PostgreSQL |
| Android ARM64 | `android-termux.zip` | 通过 Termux 运行 Go 示例服务和 PostgreSQL |

[GitHub Releases](https://github.com/kingsword09/server-bench/releases)

### Mac mini

1. 在系统设置的「网络」中查到 Mac 的局域网 IPv4，稍后填到 Windows 面板。
2. 安装 [Homebrew](https://brew.sh/zh-cn/)，解压 `macos.zip`，在终端进入解压后的 `macos` 目录，例如 `cd ~/Downloads/macos`。
3. 执行下面的命令，把 `--runner-ip` 改成 Windows 的 IP。脚本通过 Homebrew 安装 `postgresql@18`，初始化独立测试库并启动 Go 服务。最后一条命令输出 Mac 测试库密码。

```bash
bash deploy/install.sh --runner-ip 192.168.1.10
~/.server-bench/benchctl status
curl -fsS http://127.0.0.1:8080/db/health
~/.server-bench/benchctl password
```

### Android 平板

1. 确认平板为 ARM64。Termux 内运行 `uname -m` 应显示 `aarch64`。把 `android-termux.zip` 下载到平板的「下载」目录，并在 Wi-Fi 详情中记下平板的 IPv4。
2. 从同一来源安装并分别打开一次 Termux 和 Termux:Boot。允许两者在后台运行，电池设置选「不受限制」，并按平板系统设置允许自启动。[Termux](https://f-droid.org/packages/com.termux/) · [Termux:Boot](https://f-droid.org/packages/com.termux.boot/)
3. 在 Termux 执行下面的命令，按提示授权访问文件，并将 `--runner-ip` 改成 Windows 的 IP。最后一条命令输出平板测试库密码。

```bash
termux-setup-storage
pkg install unzip
unzip ~/storage/downloads/android-termux.zip -d ~
cd ~/android-termux
bash deploy/install.sh --runner-ip 192.168.1.10 --boot
~/.server-bench/benchctl status
curl -fsS http://127.0.0.1:8080/db/health
~/.server-bench/benchctl password
```

`--boot` 会安装 Termux:Boot 启动脚本。锁屏长测前可执行 `termux-wake-lock`，结束后执行 `termux-wake-unlock`。

两台被测端默认使用 HTTP `8080` 和 PostgreSQL `5432`。若端口已占用，可在部署时指定 `--listen :18080` 或 `--pg-port 55432`，并把对应值填到面板。若被测端有防火墙，允许 Windows 的 IP 访问这两个端口。示例服务的写入接口适合部署在测试网络内。

### Windows 发压机

1. 解压 `windows-amd64.zip`，在解压后的 `windows-amd64` 目录打开 PowerShell。包内自带 k6 和 pgbench。若系统缺少 `VCRUNTIME140.dll`，先安装 [微软 x64 Visual C++ 运行库](https://aka.ms/vc14/vc_redist.x64.exe)。
2. 输入两台被测端的测试库密码，打开面板。若只测试 HTTP，可以直接双击 `启动压测.bat`。

```powershell
$env:BENCH_MAC_PASSWORD = ([pscredential]::new('server_bench', (Read-Host 'Mac mini 测试库密码' -AsSecureString))).GetNetworkCredential().Password
$env:BENCH_ANDROID_PASSWORD = ([pscredential]::new('server_bench', (Read-Host 'Android 测试库密码' -AsSecureString))).GetNetworkCredential().Password
.\server-bench.exe -open
```

3. 在 `http://127.0.0.1:8787` 打开「目标与配置」，按下表添加目标。HTTP 地址用 `http://设备IP:8080`，PostgreSQL 主机填同一设备 IP。数据库和用户均为 `server_bench`，端口默认 `5432`，SSL 选 `disable`。已有 `config.json` 的用户可继续使用它。
4. 点每个目标的「检查连接」。HTTP 会请求实际使用的固定响应路径，PostgreSQL 会检查登录和测试表。通过后进入「实时压测」，选择「快速验收」，先跑 Go HTTP，再跑 PostgreSQL 点查或 Go + PostgreSQL。
5. 快速验收通过后，两台设备依次运行相同的正式档位。在「设备对比」选择两台设备和场景，查看吞吐、P95/P99 和通过状态。

| 设备 | 目标 ID | 密码环境变量 |
| --- | --- | --- |
| Mac mini | `mac-mini` | `BENCH_MAC_PASSWORD` |
| Android 平板 | `android` | `BENCH_ANDROID_PASSWORD` |

也可把 `config.example.json` 复制为同目录的 `config.json`，替换示例 IP 后启动。想通过批处理启动数据库压测时，可清空目标的「密码环境变量」，改用 `%APPDATA%\postgresql\pgpass.conf`，每行填写 `主机:端口:数据库:用户名:密码`。

「快速验收」预热 2 秒并采样 10 秒，默认发出 10 RPS 或使用 2 个数据库客户端。如果已有配置里没有该档，可以把随包示例配置中 `id` 为 `smoke` 的档位加入配置。正式档位按 10、25、50、100 RPS 或 1、4、16、32 个数据库客户端逐档运行。每档预热 30 秒，正式采样 5 分钟。正式档通过线为 P95 ≤ 200 ms、失败率 ≤ 0.1%，HTTP 还要求成功完成数达到计划的 99%。可为 PostgreSQL 设置最小 TPS。默认长测档为 25 RPS、8 小时，`seconds` 最大支持 86,400。

HTTP 自定义固定路径时按 2xx 判定。混合场景的读写路径可用 `{id}`，读取响应应包含 `id`、`payload`、`version`，写入响应应包含 `id` 和更新后的 `version`。已有 PostgreSQL 测试库可用 `psql -v ON_ERROR_STOP=1 -v rows=100000 -f benchmarks/init.sql` 初始化，需要具备建表权限。该 SQL 会重置 `bench_items` 表。

## 被测端日常管理

首次部署默认创建 100,000 行测试数据。两台设备可同时指定 `--rows`，并把 Windows 配置里的 `rows` 调成相同值。重跑安装会保留数据。恢复初始数据前先停止发压，再分别运行 `benchctl reset` 重建测试表。

```bash
~/.server-bench/benchctl start
~/.server-bench/benchctl stop
~/.server-bench/benchctl restart
~/.server-bench/benchctl logs go
~/.server-bench/benchctl logs postgres
~/.server-bench/benchctl reset 100000
```

## Android 锁屏和重启验收

在 Windows 上运行持续探测，再锁屏或重启平板。探测 CSV 记录采样时间、HTTP 和 PostgreSQL 可达性、探测耗时及 Go 服务启动时间。用最后一次失败与首次恢复之间的时间估计中断，并记录首次解锁时间。把 Windows 保持唤醒后，可同时在网页运行长测档观察吞吐、延迟和错误率。

```powershell
.\server-bench.exe -probe android -interval 5s -duration 8h
curl.exe -X POST http://192.168.1.22:8080/items/1
# 记录写入响应中的 version，重启后确认读取的 version 大于等于它。
curl.exe http://192.168.1.22:8080/items/1
```

## 报告与指标

- `results/<轮次>/report.html` 可直接打开，`report.csv` 可用 Excel 分析。两者记录设备、场景、档位、软件版本及通过状态。报告内的下载链接与同目录文件关联，分享时可一起复制。
- `report.json` 保存当轮配置与结果，`timeline.csv` 保存实时采样，`tool.log` 和 `warmup.log` 保存工具输出。k6 保存自己的指标摘要，pgbench 保存抽样的逐事务日志。
- HTTP 吞吐为完成的请求数除以正式场景时长，包含失败响应，并单独显示失败率、未启动迭代及成功占计划比例。PostgreSQL 实时延迟是 pgbench 报告的区间均值，最终 P95/P99 由逐事务日志估算。默认 `pgSample: 0.1` 抽取 10%，`1` 记录全部事务。长测时抽样率会影响日志大小。
- Go 示例服务可提供进程 CPU、Go 堆、goroutine、GC 和池等待统计。一个 CPU 核心相当于 100%，连接池等待时间为自服务启动以来的累计值。配置了数据库地址时可采集同一测试库的可见锁等待连接数。资源时间序列也写入 `timeline.csv`。
- 长测期间可同时记录接电、网络、锁屏、首次解锁等时间。设备对比页要求场景、负载参数、阈值、发压工具版本和源码版本匹配，报告保留各设备的网络备注与服务版本。

## 从源码运行和打包

使用 Go 1.25 或更高版本。命令行运行发压面板时，`k6` 和 `pgbench` 从 `PATH` 读取。部署脚本也支持直接使用仓库源码构建服务。

```bash
go test ./...
go run ./runner -open
bash deploy/package.sh
```

打包脚本在 macOS 或 Linux 上使用 Go、Git、curl、shasum、Python 3 和 unzip，生成 `dist/windows-amd64.zip`、`dist/macos.zip`、`dist/android-termux.zip` 及 `SHA256SUMS`。在 Git tag 对应的干净工作区运行脚本，三个包使用同一个 Git revision。实际目标配置、密码文件和结果目录由 Git 忽略。
