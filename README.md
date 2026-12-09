# OpenList 网盘自动搬家与短剧追更平台

基于 Go 的轻量单文件服务：把「网盘搬家 + 短剧追更」做成一个自带网页控制台的小程序，专为与 **OpenList 同机运行的低配 VPS**（1 核 ARM64 / AMD64 都能跑）设计。零 CGO、零外部数据库、`go:embed` 内嵌前端，一个二进制 + 一个 systemd 服务即可。

- 网页控制台内嵌，不用另装 Nginx 之外的任何前端
- 数据全部落在本地 SQLite（WAL），敏感配置 AES-256-GCM 加密
- 目标盘独立日配额 + 随机停顿 + 429 熔断冷静锁，互不影响
- 单下载 + 单上传的限量蓄水池，磁盘红线保护，适合 1 核小机器

---

## 🚀 一键安装（推荐）

在**运行 OpenList 的那台 VPS** 上执行（要求 root、systemd、curl）：

```bash
curl -fsSL https://raw.githubusercontent.com/guihuatu2022/2027-openlist-helper/main/install.sh | sudo bash
```

如果 VPS 访问 GitHub 困难，用镜像加速（脚本与二进制走同一个代理，任选其一）：

```bash
# 方式一：gh-proxy（已验证可用）
curl -fsSL https://gh-proxy.com/https://raw.githubusercontent.com/guihuatu2022/2027-openlist-helper/main/install.sh | sudo GH_PROXY=https://gh-proxy.com/ bash

# 方式二：jsDelivr 取脚本 + gh-proxy 取二进制
curl -fsSL https://cdn.jsdelivr.net/gh/guihuatu2022/2027-openlist-helper@main/install.sh | sudo GH_PROXY=https://gh-proxy.com/ bash

# 方式三：已有本地代理（如 10808 端口的 SOCKS5）时，直接让 curl 走代理
curl -fsSL --proxy socks5h://127.0.0.1:10808 https://raw.githubusercontent.com/guihuatu2022/2027-openlist-helper/main/install.sh | sudo bash
```

安装脚本会自动完成：

1. 识别 `amd64` / `arm64`，从 **Releases** 下载对应二进制；
2. 下载 `checksums.txt` 校验 SHA256，校验失败立即中止；
3. 写入 `/etc/systemd/system/openlist-helper.service`（含 `NoNewPrivileges`、`ProtectSystem=full` 等沙箱项）；
4. 启动服务并做一次 `/api/health` 健康检查；
5. 数据保存在 `/opt/openlist-helper/data`，缓存放在 `/opt/openlist-helper/cache`。

默认只监听 **`127.0.0.1:18080`**（不暴露公网）。安装完成后：

| 项 | 值 |
| :--- | :--- |
| 本机地址 | `http://127.0.0.1:18080` |
| 健康检查 | `curl http://127.0.0.1:18080/api/health` |
| 默认账号 | `admin` / `admin123` |

> ⚠️ 首次登录后请立刻到 **「3. 运行与排障 → 🔑 后台安全」** 修改密码。密码使用 PBKDF2-SHA256 加随机盐保存，改密会使其它设备上的登录立即失效。

### 升级 / 卸载

```bash
# 升级：重跑安装脚本即可，数据目录不受影响
curl -fsSL https://raw.githubusercontent.com/guihuatu2022/2027-openlist-helper/main/install.sh | sudo bash

# 卸载：停服务、删二进制与 unit 文件，保留 /opt/openlist-helper/data
curl -fsSL https://raw.githubusercontent.com/guihuatu2022/2027-openlist-helper/main/install.sh | sudo bash -s uninstall
```

### 自定义监听地址 / 内存上限

```bash
curl -fsSL https://raw.githubusercontent.com/guihuatu2022/2027-openlist-helper/main/install.sh \
  | sudo LISTEN_ADDR=127.0.0.1:18080 GOMEMLIMIT_VAL=256MiB bash
```

### 配 HTTPS 反向代理（强烈建议）

**Caddy**（自动签证书，两行搞定）：

```caddyfile
helper.example.com {
    reverse_proxy 127.0.0.1:18080
}
```

**Nginx** 片段：

```nginx
location / {
    proxy_pass http://127.0.0.1:18080;
    proxy_http_version 1.1;
    proxy_set_header Host $host;
    proxy_set_header X-Forwarded-Proto $scheme;   # 让助手自动给 Cookie 加 Secure
    proxy_buffering off;                            # 实时日志是 SSE，需关闭缓冲
    proxy_read_timeout 1h;                          # 大文件上传/长连接
    client_max_body_size 0;
}
```

---

## ⚙️ 装好后的四步配置

1. **⚙️ 资源与规则 → OpenList 与短剧源站**
   - OpenList 地址优先填 `http://127.0.0.1:5244`（同机内网直连，别绕公网 CDN）；
   - 短剧源站填主/备地址与**访问暗号**（程序会把它放进 `User-Agent: HGClient/<暗号>`，源站只认这个头）；
   - 「列表接口路由」常见为 `/api/videos`；分集/播放路由留空会自动按候选路径探测，特殊站点可填 `/api/videos/{id}`、`/api/play`（支持 `{id}`、`{ep}` 占位符）；
   - 点「一键自动探测短剧接口」会回填列表路由，并报告清单数量、分集与播放接口是否可用。
2. **网盘存储池**：给每个目标盘设日体积上限、日文件上限、上传后随机停顿区间、熔断冷静锁时长。
3. **✨ 加工套餐**：内置「原样不动 / 短剧标准 / 番号刮削」，可新建；用页面里的模拟器先试算命名效果。
4. **任务规则**：
   - `move` = 跨盘搬家（源路径 → 目标路径）；
   - `drama_track` = 短剧追更/补新（目标盘 + 目标路径 + 加工套餐）。

最后到 **📅 追更与排班**：刷新云端清单 B → 盘点本地网盘 → **先 Dry-Run 演习** → 开始干活。

> 注意：搬家规则只搬源目录下的**一级文件**，子目录不会递归搬运；需要整目录迁移请先用 OpenList 原生移动。

---

## 🔧 运维速查

```bash
systemctl status openlist-helper          # 服务状态
journalctl -u openlist-helper -f          # 实时日志（业务日志同时打到 stdout）
systemctl restart openlist-helper         # 重启
du -sh /opt/openlist-helper/{data,cache}  # 看数据与缓存占用
curl -s http://127.0.0.1:18080/api/health # 健康检查
```

- **备份**：`/opt/openlist-helper/data/helper.db` 是全部账本与配置；系统每天 22:30 会自动做一次 `VACUUM INTO` 快照到 `data/backups/` 并保留 7 天。迁移机器时连同 `data/.master.key` 一起拷贝（否则密文无法解密）。
- **重置**：停服务后删除 `data/helper.db*` 与 `data/.master.key`，重启即恢复出厂（密码回到 `admin123`）。
- **磁盘**：缓存目录默认 2GB 红线，低于红线会暂停下载；无主缓存会在启动时自动回收。

---

## 🧩 功能特性

| 能力 | 说明 |
| :--- | :--- |
| 双清单免扫盘 | 本地账本 A + 云端索引 B，已完结冷剧不再重复遍历目录，降低网盘风控 |
| 追更 / 补新 | 差异结果按集拆运输单（`drama:<规则>:<源站ID>:<集号>` 幂等），拿分集直链后 `ffmpeg -threads 1` 无损转封装 |
| 限量蓄水池 | 单下载协程 + 单上传协程，最多缓冲 N 集（默认 2），磁盘红线保护 |
| 入池体检 | `ffprobe` 校验视频流与时长，损坏或假文件直接进隔离箱 |
| 防静默覆盖 | 目标同名同大小直接去重；同名异大小隔离人工核对 |
| 强校验 | 上传后回查远端字节数（3 次退避重试），通过才删本地缓存、按规则清理源文件 |
| 分盘风控 | 日体积/日文件/新剧保底比例、随机停顿、连续 3 次失败或 429 触发冷静锁 |
| 可观测 | 网页实时日志（SSE）、隔离箱一键重试、每日战报邮件、Telegram/Webhook 告警 |

---

## 🛠 从源码构建 / 本地开发

```bash
git clone https://github.com/guihuatu2022/2027-openlist-helper.git
cd 2027-openlist-helper
go mod download
go vet ./...
go test ./...
go build -o openlist-helper .

# 本地跑（数据落在 ./data、./cache）
./openlist-helper --listen 127.0.0.1:18080 --data ./data --cache ./cache
```

- **发布**：推 `v*` 标签（或手动触发 Actions 的 `workflow_dispatch`）即自动构建 `linux/amd64` + `linux/arm64` 并生成 `checksums.txt`。CI 会先跑 `gofmt`、`go vet`、`go test` 与 `go.mod/go.sum` 一致性校验，全绿才出包。
- **目录结构**：

```text
main.go                 装配入口（config → store → openlist → engine → web）
internal/config         配置模型、默认值、AES-GCM 密钥盒与日志脱敏
internal/store          SQLite 建表/播种、CRUD、运输单、日配额、备份、PBKDF2 口令
internal/engine         双清单差异、运输单入队（搬家/追更）、双工流水线、配额与熔断
internal/openlist       OpenList /api/fs/* 封装、流式上下行、429 识别与 401 续期
internal/source         短剧源站客户端（探测路由、拉清单、拉分集）
internal/naming         清洗 → 反查 → 模板渲染 → 兜底；繁简归一
internal/media          ffmpeg 转封装、ffprobe 体检、封面解密、磁盘余量
internal/notify         战报 HTML、SMTP（465/587）、Telegram、Webhook
internal/web            HTTP 路由、Cookie 会话、SPA 托管
```

---

## ❓ 常见问题

**安装脚本下载失败？**
仓库还没有 Release，或 VPS 访问 GitHub 受限。先确认 Actions 已构建成功（仓库 **Actions** 页变绿、**Releases** 有产物），再试 `GH_PROXY=https://ghproxy.net/`。

**浏览器打不开 18080？**
服务只监听回环，需要在 VPS 上配反代（见上）或用 SSH 隧道：`ssh -L 18080:127.0.0.1:18080 root@你的VPS`，然后本地打开 `http://127.0.0.1:18080`。

**追更一直失败？**
99% 是没装 `ffmpeg` 或源站分集接口结构不匹配。先 `apt install -y ffmpeg`，再在「运行与排障」看隔离箱里的具体报错。分集接口需返回 `{"data":[{"episode_no":1,"play_url":"..."}]}` 且地址是 ffmpeg 能直读的 m3u8/mp4。

**忘记后台密码？**
删 `data/helper.db` 与 `data/.master.key` 重启会重置为 `admin/admin123`（账本同时清空）；只想改密可直接用数据库里的旧密码登录后改。

**为什么磁盘余量显示 10240MB？**
本地 Windows/macOS 开发时是占位实现；Linux 上使用 `statfs` 真实计算。

---

## 🔌 短剧源站接口契约（默认实现）

所有请求都会携带 `User-Agent: HGClient/<访问暗号>`、`Accept: application/json, */*`；返回 420/429 视为限流。

| 用途 | 方法与路径 | 说明 |
| :--- | :--- | :--- |
| 清单 | `GET /api/videos?page=N` | 分页拉取，按 `data.pagination.pages` 或 `has_more` 判断下一页；自动兼容 `items/list/dramas/rows/records/results/videos/series/books` 等容器键 |
| 分集 | `GET /api/videos/{id}` | 依次尝试 `/api/videos/{id}/episodes`、`/api/drama/detail`、`/api/detail`，以及 `?id=` / `?video_id=` / `?drama_id=` 传参 |
| 播放 | `POST /api/play` | body `{"id": <剧ID>, "ep": <集号>}`，返回 `data.streams.{main,hevc,preview}` 或 `video_url/play_url/url/...`；`data.cdn.headers` 会透传给 ffmpeg |
| 探活 | `GET /api/health`、`/api/site/categories/video` | 探测时额外尝试，失败不致命 |

字段别名（节选）：剧 ID `id/drama_id/book_id/series_id/vid`，剧名 `title/name/drama_name/book_name`，总集数 `total_episodes/episode_count/last_episode/total`，封面 `cover/poster/cover_url/thumb`；集号 `ep_num/episode/ep/index/sort/num`，地址 `video_url/play_url/url/mp4_url/src`。

> 站点结构不同时，优先在网页里填写「分集接口路由 / 播放接口路由」覆盖，无需改代码；只有返回体结构完全不同才需要调整 `internal/source/drama.go`。

## ⚠️ 已知限制

- 目录不做递归搬运，只搬一级文件；
- 强校验以字节数为准，未比对哈希/时长；
- 隔离箱失败单保留缓存 24 小时（磁盘告急时 5 分钟）供人工重试，之后自动清理；
- 无数据库结构迁移框架，跨大版本升级前请先备份 `data/helper.db`；
- 追更已支持常见的清单/详情/播放三段式接口，但**封面下载与按剧名搜索反查**尚未接线；特殊站点若返回体结构完全不同，仍需调整 `internal/source/drama.go`。
