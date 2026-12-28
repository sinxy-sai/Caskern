<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="assets/mark-dark.svg">
    <img width="88" alt="Caskern" src="internal/dashboard/static/mark.svg">
  </picture>
</p>

<h1 align="center">Caskern</h1>
<p align="center">一个用 Go 实现的小型 Linux 容器运行时，内置命令行和中文网页控制台。</p>
<p align="center">
  <a href="https://github.com/sinxy-sai/Caskern/releases/latest">下载最新版本</a> ·
  <a href="https://github.com/sinxy-sai/Caskern/actions/workflows/ci.yml">持续集成</a> ·
  <a href="LICENSE">MIT</a>
</p>

![Caskern 控制台，展示运行中和已停止的示例容器](assets/dashboard.png)

Caskern 直接使用 Linux 命名空间、OverlayFS 和 cgroup v2。无需安装 Docker、containerd 或 runc。每个运行中的容器有一个监控进程，关闭控制台后仍可用命令行管理它。

**想了解容器原理？** 阅读[《从一条 run 命令读懂 Docker 和 Caskern》](https://github.com/sinxy-sai/Caskern/blob/main/docs/architecture.md)，对照两套架构和 Go 源码，再用三个离线实验观察 PID、文件写入、资源限额和退出码。

**适用范围**　用于学习容器原理和在本机执行可信程序。需要 Linux root 权限，容器共享宿主内核。本版没有用户命名空间映射、完整的 seccomp 策略或独立虚拟机隔离。请勿用于运行不可信代码或多租户生产环境。

## 快速开始

### Windows x64

准备好一个可用的 **WSL2 x86_64 Linux 发行版**，推荐 Ubuntu。可用 `wsl -l -v` 检查。下载并解压 `windows-amd64.zip`，双击 `caskern.exe` 打开控制台，点击「启动示例容器」即可离线体验。保持终端窗口打开，按 Ctrl+C 关闭控制台服务。

也可以在解压目录中使用 PowerShell。

```powershell
.\caskern.exe version
.\caskern.exe run --rm caskern/hello
.\caskern.exe ui
```

Windows 启动器将随包提供的 Linux 引擎放入 WSL2 的 `/var/lib/caskern/bin`，校验文件摘要后以该发行版的 root 用户执行。默认使用 WSL 的默认发行版。如需指定，在运行前设置 `$env:CASKERN_DISTRO = "Ubuntu"`。发行版应提供 `sh`、`gzip`、`sha256sum` 和基本的 Linux 命令。设置 `$env:CASKERN_NO_BROWSER = "1"` 可关闭自动打开浏览器的行为。

### Linux x86_64 和 ARM64

选择对应的 `linux-amd64.tar.gz` 或 `linux-arm64.tar.gz`。建议使用 Linux 5.10 或更新版本，启用 OverlayFS、PID、UTS、IPC、mount 和 network 命名空间，数据目录放在支持 OverlayFS 上层的本地 Linux 文件系统中。

```sh
tar -xzf caskern-v0.1.0-linux-amd64.tar.gz
sudo ./caskern run --rm caskern/hello
sudo ./caskern ui
```

打开终端输出的完整链接。控制台仅监听 `127.0.0.1`，每次启动生成新的访问令牌。请勿转发端口或分享该链接。默认端口为 7331，可用 `ui --port 0` 自动选择空闲端口。

## 运行示例

内置的 `caskern/hello:latest` 不需要联网。默认打印主机名、PID 和平台后退出，`--watch` 让它留在后台并定期写日志。

```sh
sudo ./caskern run -d --name demo caskern/hello --watch
sudo ./caskern ps
sudo ./caskern logs demo
sudo ./caskern stop demo
sudo ./caskern inspect demo
sudo ./caskern start demo
sudo ./caskern stop demo
sudo ./caskern ps -a
sudo ./caskern rm demo
```

可从 Docker Hub 和 GitHub Container Registry 匿名拉取公开 Linux 镜像。镜像名之后的参数替换镜像的 `Cmd`，保留 `Entrypoint`。宿主机负责拉取镜像，容器默认使用独立网络命名空间，无外网连接。

```sh
sudo ./caskern pull alpine:3.21
sudo ./caskern run --rm -e MESSAGE=hello alpine:3.21 sh -c 'echo "$MESSAGE"; cat /etc/alpine-release'
sudo ./caskern run --rm ghcr.io/astral-sh/uv:0.6.17 --version
sudo ./caskern images
sudo ./caskern rmi alpine:3.21
```

也可以导入本地根文件系统 tar 或 tar.gz，归档的顶层应直接包含 `bin/`、`lib/` 等目录。导入格式与 `docker export` 生成的根文件系统对应，暂不支持 `docker save` 镜像包。

```sh
sudo ./caskern import ./rootfs.tar.gz local/base:1
sudo ./caskern run --rm local/base:1 /bin/sh -c 'echo ready'
sudo ./caskern run --rm --memory 64 --pids-limit 32 caskern/hello
```

## 命令

| 命令 | 用途 |
| --- | --- |
| `run [-d] [--rm] [--name NAME] [-e KEY=value] IMAGE [ARG...]` | 创建容器。前台返回程序退出码，`-d` 后台运行，`--rm` 在退出后清理 |
| `run --memory MiB --pids-limit N ...` | 设置内存和任务数上限。需要 cgroup v2 对应控制器可写，未指定时不设上限 |
| `ps [-a]` | 列出运行中或全部容器 |
| `inspect NAME` / `logs NAME` | 查看 JSON 记录或合并的标准输出和错误输出 |
| `stop [-t 秒数] NAME` / `start NAME` | 先发送 TERM，默认 3 秒后发送 KILL。重新启动会沿用命令和可写层 |
| `rm NAME` | 删除已停止容器、可写层和日志 |
| `pull IMAGE` / `images` / `rmi IMAGE` | 缓存、列出和删除镜像。仍被引用的镜像需先移除相关容器 |
| `import FILE IMAGE` | 导入根文件系统。文件名 `-` 表示标准输入 |
| `ui [--port PORT]` | 启动本机控制台 |

容器可用名称、完整 ID 或至少 4 位且唯一的 ID 前缀指定。Linux 的数据目录默认在 `/var/lib/caskern`，可用 `sudo env CASKERN_HOME=/绝对路径 ./caskern ...` 指定其他 root 所有、权限为 0700 的目录。请勿使用 WSL 的 `/mnt/c` 作为数据目录。`inspect` 和本地元数据包含传入的环境变量，请避免在命令或环境变量中保存密钥。

## 实现与边界

- `internal/registry` 处理公开仓库令牌、架构选择、清单和 SHA-256 校验。支持 OCI 与 Docker schema 2 的未压缩或 gzip 层。同名镜像直接复用本地缓存，更新前需先移除引用和旧镜像。
- `internal/engine` 通过 `os.Root` 约束解包路径，用两次扫描处理 whiteout。单个下载层或导入包上限 1 GiB，每个镜像最多 128 层、20 万项、2 GiB 的累计文件内容。列表大小按累计文件内容估算。
- 每个容器拥有独立可写层。进程切换根目录、挂载只读 `/proc`、建立私有 `/dev`、移除 Linux capabilities 并启用 `no_new_privs` 后执行目标命令。容器内程序作为 PID 1，需自行处理信号和回收子进程。
- 日志到达 8 MiB 时重置，网页显示最近 128 KiB。界面静态资源随 Go 二进制嵌入。网页接口校验 Host、Origin 和会话令牌。
- 当前版本不含 Dockerfile 构建、端口映射、卷挂载、交互式 TTY、私有仓库登录或 Docker API 兼容层。

## 开发与验证

使用 Go 1.25 或更高版本。关闭 CGO 可生成适用于内置示例的静态二进制文件。

```sh
go test ./...
go vet ./...
CGO_ENABLED=0 go build -trimpath -o dist/caskern ./cmd/caskern
sudo bash scripts/smoke.sh ./dist/caskern
```

端到端测试会在 `/var/tmp` 创建临时目录并清理，使用宿主机的 `sh`、`cat` 和动态链接库构造离线镜像。发布时额外需要 x86_64 MinGW 的 `windres`，也可以通过 `WINDRES` 环境变量指定其路径。

```sh
go run ./scripts/release.go v0.1.0
```

产物位于 `dist/`，包含 Linux 双架构压缩包、带图标和内嵌引擎的 Windows x64 压缩包以及 `SHA256SUMS`。在下载目录用 `sha256sum -c SHA256SUMS --ignore-missing` 或 PowerShell 的 `Get-FileHash` 核对文件。

## 许可证

项目采用 [MIT 许可证](LICENSE)。Go 运行时及依赖的许可文本见 [THIRD_PARTY_NOTICES.txt](THIRD_PARTY_NOTICES.txt)。
