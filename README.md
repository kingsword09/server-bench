# Server Bench

在 Windows 上发压，用同一套测试数据和负载分别测试 Mac mini 与 Android 平板。浏览器面板支持实时曲线、历史报告，以及相同场景和档位的设备对比。

| 场景 | 负载方式 | 测量内容 |
| --- | --- | --- |
| Go HTTP | k6 固定到达率，默认请求 `GET /http` | RPS、P95/P99、失败率、未启动迭代 |
| PostgreSQL 点查 | pgbench 固定并发，随机主键查询 | TPS、事务 P95/P99、失败率 |
| PostgreSQL 读写 | pgbench 固定并发，事务内递增随机行的版本 | TPS、事务 P95/P99、失败率 |
| Go + PostgreSQL | k6 固定到达率，默认 80% 查询和 20% 更新 | RPS、P95/P99、失败率、Go 连接池和 PostgreSQL 锁等待 |

## 1. 部署被测端

先查出 Windows 发压机在局域网里的 IPv4。下面用 `192.168.1.10` 举例。两台被测设备默认开放 Go HTTP `8080`，PostgreSQL 使用 `5432`。传入 `--runner-ip` 后，测试库接受该 IPv4 的密码认证和本机回环连接。若被测端有防火墙，允许 Windows 访问这两个端口。示例服务有写入端点，部署在测试网络内。

### Mac mini

解压 `macos.zip`，进入其中的 `macos/` 目录。有 Homebrew 时，安装脚本使用 `postgresql@18`。脚本创建一个独立测试集群。若端口已被使用，为两台机器指定同一个可用的 `--pg-port`，并更新 Windows 目标端口。

```bash
bash deploy/install.sh --runner-ip 192.168.1.10
~/.server-bench/benchctl status
~/.server-bench/benchctl password
```

### Android 平板

安装同一来源的 Termux 与 Termux:Boot，分别打开一次。给 Termux 和 Termux:Boot 设置允许后台运行，电池优化选择「不受限制」，并按平板品牌设置允许自启动。首次部署依赖 Termux 软件源和网络。

把 `android-termux.zip` 放进下载目录，在 Termux 中运行以下命令。压缩包提供 ARM64 服务，适用于 `uname -m` 返回 `aarch64` 的平板。

```bash
termux-setup-storage
pkg install unzip
unzip ~/storage/downloads/android-termux.zip -d ~
cd ~/android-termux
bash deploy/install.sh --runner-ip 192.168.1.10 --boot
~/.server-bench/benchctl status
~/.server-bench/benchctl password
```

`--boot` 写入 `~/.termux/boot/90-server-bench`，开机时申请唤醒锁并启动两个服务。正式锁屏前可在 Termux 执行 `termux-wake-lock`。停止长测后可用 `termux-wake-unlock` 释放。

macOS 与 Termux 的管理命令一致。首次创建 100,000 行测试数据。两台机器可同时指定 `--rows`，并把 Windows 配置里的 `rows` 调成相同值。重跑安装保留数据。需要恢复初始数据时，停止发压后分别运行 `benchctl reset`，它会清空测试表并重建数据。为比较设备性能，记录并尽量对齐 PostgreSQL 大版本、数据库参数和 Go 池大小。

```bash
~/.server-bench/benchctl start
~/.server-bench/benchctl stop
~/.server-bench/benchctl restart
~/.server-bench/benchctl logs go
~/.server-bench/benchctl logs postgres
~/.server-bench/benchctl reset 100000
```

## 2. 在 Windows 设置目标并运行

1. 解压 `windows-amd64.zip`，双击 `启动压测.bat`。面板在 `http://127.0.0.1:8787`，包内包含 k6 1.5.0 和 pgbench 18.7。若 Windows 缺少 `VCRUNTIME140.dll`，安装微软的 x64 Visual C++ 运行库后重试。[微软运行库下载](https://aka.ms/vc14/vc_redist.x64.exe)
2. 在「目标与配置」添加两台设备，填写 IP、HTTP 地址、PostgreSQL 端口以及网络备注。部署包创建的数据库和用户都是 `server_bench`。也可把 `config.example.json` 复制成同目录的 `config.json`，替换里面的示例 IP 后启动。
3. 若目标填写了密码环境变量，在同一个 PowerShell 窗口设置变量后启动。密码仅用于连接 PostgreSQL，也可清空面板中的环境变量名称，改用 libpq 密码文件 `%APPDATA%\postgresql\pgpass.conf`。每行格式为 `主机:端口:数据库:用户名:密码`。
4. 打开「实时压测」，按同一场景和档位分别跑两台设备。打开「设备对比」，查看相同条件下各设备最近一轮完整结果及最高通过档位。

```powershell
$env:BENCH_MAC_PASSWORD = Read-Host "Mac mini 测试库密码"
$env:BENCH_ANDROID_PASSWORD = Read-Host "Android 测试库密码"
.\server-bench.exe -open
```

首轮可在「负载档位与通过阈值」中把某档的 `seconds` 改为 10、`warmup` 改为 2，用于验证连通性。默认正式档位按 10、25、50、100 RPS 或 1、4、16、32 个数据库客户端逐档运行。每档预热 30 秒，正式采样 5 分钟。通过线为 P95 ≤ 200 ms、失败率 ≤ 0.1%，HTTP 还要求成功完成数达到计划的 99%。可为 PostgreSQL 额外设置最小 TPS。默认长测档为 25 RPS、8 小时，`seconds` 最大支持 86,400。

HTTP 自定义固定路径时按 2xx 判定。混合场景的读写路径可用 `{id}`，读取响应应包含 `id`、`payload`、`version`，写入响应应包含 `id` 和更新后的 `version`。已有 PostgreSQL 测试库可用 `psql -v ON_ERROR_STOP=1 -v rows=100000 -f benchmarks/init.sql` 初始化，需要具备建表权限。该 SQL 会重置 `bench_items` 表。

## 3. Android 锁屏和重启验收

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
