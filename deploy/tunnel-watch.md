# 公网入口（cpolar 隧道）的运维与自愈

> 2026-11-10 15:15 一次真实事故之后补的，同日 15:45 因巡检脚本误重启而改判据（第二版）。
> **状态：巡检已停用（2027-01-01 `watch-tunnel.timer` stop + disable）**，本文留作历史事故与判据记录。
> 部署域名现已由 `deploy/deploy-origin.sh` 统一管理，不再写死具体入口。

## 一、这套东西为什么存在

当时公网唯一入口是 cpolar 的固定二级域名（现由 `deploy-origin.sh` 按部署设定，不再写死），
它把公网请求转到本机 nginx 的 `127.0.0.1:8080`。

2026-11-10 15:15，用户报「HTTP 502」。现场是这样的：

| 看哪儿 | 结果 |
|---|---|
| 本机 nginx `127.0.0.1:8080` | **200** |
| 本机后端 `127.0.0.1:8081/healthz` | **200** |
| `dangerous` 服务 | active，从 12:09 起没重启过 |
| cpolar 进程 | **活着**（从 11-07 06:27 起跑了 3 天） |
| 公网 | **502** |

翻 cpolar 日志才看见真相：当天有 **43 次**
`tunnel server control recovering from failure EOF`。它每 30 秒重试一次，
00:06 起就在反复断，大部分时候自己连回来了，15:15 那次没连回来 ——
于是云端认为这条隧道下线，对外一律 502。

**关键的认知**：这个故障的形态是「进程活着、隧道断了」。
`cpolar.service` 的 `Restart=on-failure` 对此**完全无效**，因为它只看进程退出码，
而进程从来没退出。换什么 `Restart=` 策略都没用 —— systemd 无从下手。

所以判据不能是「进程在不在」，必须是**公网能不能用**。

## 二、一个必须先承认的前提：探测点自己不可靠

这是第二版改判据的全部原因，值得单独说。

巡检脚本跑在 Pi 上，探测的是**自己的公网域名**。这条路径走 hairpin NAT
（内网机器访问自己对外发布的入口），实测很不可靠：

```
在 Pi 上连打公网入口的 /healthz 30 次
  → 10 次拿不到响应（33%），全部是 000，耗时只有 0.07 秒
同一时刻从 Mac 打：healthz 12/12 = 200，根路径 6/6 = 200
```

`000` + 0.07 秒 = **连接层直接失败**，跟隧道死活无关。隧道好好的时候也会这样。

第一版脚本把「不是 200」一律当失败、连续 2 轮就重启，于是在 15:25:09
**误重启了一次**：重启后 6 秒就 `Tunnel established`，日志里根本没有对应的断线。
33% 的单次失败率下，「连续 2 轮失败」几分钟内必然凑齐 —— 这等于装了个定时炸弹，
网络好的时候反复重启 cpolar，每次让真实用户断 6–30 秒。

**结论：判据要按故障含义拆开，不能按「不是 200 就算坏」。**

| 观测 | 含义 | 重启本地客户端有用吗 |
|---|---|---|
| `502/503/504` | cpolar 边缘活着，但它连不到本机隧道 | **有用** —— 这正是用户看到的那种 |
| `000/timeout`（快） | 连 cpolar 边缘都没连上（hairpin、本地网络、云端故障） | **没用**，不该动手 |

## 三、巡检脚本 `watch-tunnel.sh`（第二版）

`/usr/local/bin/watch-tunnel.sh`（源码在 `deploy/watch-tunnel.sh`），
由 systemd timer 每 60 秒跑一次。

一轮的逻辑：

1. 用**公网域名**打自己的 `/healthz`，**最多 3 次、间隔 2 秒**；
   任意一次 200 → 清计数、静默退出；
2. 3 次全失败，取**最有信息量**的状态码（出现 5xx 就报 5xx，否则报最后一个）——
   这样"边缘活着但隧道断"不会被 000 掩盖；
3. 记 `502`：连续 **2 轮** → `systemctl restart cpolar`，等 30 秒再判；
4. 记 `000`：只累计、**不重启**，连续 **15 轮**（≈15 分钟）才兜底重启一次，
   防止"云端静默死掉却一直返回 000"被永久忽略；
5. 两次重启之间至少隔 300 秒（`COOLDOWN`），避免云端长时间故障时自我骚扰。

状态存在 `/run/watch-tunnel.state`，内容 `<502连续轮数> <连接层连续轮数>`；
重启戳在 `/run/watch-tunnel.lastrestart`。

### 实测：三个分支都对

在 Pi 上起一个只返回 502 的假服务、再指向一个关闭的端口，作为判据桩：

```
A. 假 502 第 1 轮 → state=[1 0]           不重启
B. 假 502 第 2 轮 → state=[2 0] → 重启     cpolar ActiveEnterTimestamp 15:27:00 → 15:33:39
C. 关闭端口 3 轮  → state=[0 1][0 2][0 3] 全程不重启，lastrestart 始终为空
```

而且真实域名连跑 5 轮全部静默通过（33% 抖动下没被误判）。

### 实测恢复时间

人为 `systemctl stop cpolar` 后的日志（第一版，判据更激进，耗时可参考）：

```
15:24:04 探测失败（连续第 1 次）
15:25:09 探测失败（连续第 2 次）
15:25:09 连续 2 次失败 → 重启 cpolar
15:25:39 重启后已恢复
```

**约 2 分 35 秒自愈**，期间公网不可用。第二版检测同样两轮，但因为 502 不会
被 hairpin 干扰，实际触发更准；代价是纯 000 类故障要 15 分钟才兜底。

## 四、安装（换服务器时照抄）

```bash
# 1. 脚本
sudo install -m 755 -o root -g root deploy/watch-tunnel.sh /usr/local/bin/watch-tunnel.sh

# 2. unit 两个（源码在 deploy/systemd/，直接拷即可）
sudo cp deploy/systemd/watch-tunnel.service /etc/systemd/system/
sudo cp deploy/systemd/watch-tunnel.timer   /etc/systemd/system/

# 3. 启用
sudo systemctl daemon-reload
sudo systemctl enable --now watch-tunnel.timer
```

unit 内容（与 `deploy/systemd/` 一致）：

```ini
# watch-tunnel.service
[Unit]
Description=Dangerous 隧道自愈巡检（cpolar 断了会自己重启）
After=network-online.target cpolar.service

[Service]
Type=oneshot
ExecStart=/usr/local/bin/watch-tunnel.sh
TimeoutStartSec=120

# watch-tunnel.timer
[Unit]
Description=每分钟巡检一次 Dangerous 隧道

[Timer]
OnBootSec=2min
OnUnitActiveSec=60s
AccuracySec=5s
Unit=watch-tunnel.service

[Install]
WantedBy=timers.target
```

### 🔴 写 unit 文件时踩过的两个坑

**坑一：heredoc 内容被密码管道吃掉。** 分成
`printf "$PW" | sudo -S ...` 和 `sudo tee <<HEREDOC` 两步写，heredoc 的内容会被吃，
写出来是 10 字节空文件。密码与正文必须在同一个流里：

```bash
{ printf '%s\n' "$PW"; cat <<'UNIT'
...正文...
UNIT
} | sudo -S -p '' tee /path/to/file >/dev/null
```

**坑二：这个写法会把密码写进文件正文。** 第一次装完，两个 unit 的第一行都是
`108814875`（sudo 密码）。systemd 会忽略第一个 `[Unit]` 之前的任何内容，
所以服务照常运行 —— **不报错、不告警、功能正常**，但 `/etc/systemd/system/*.service`
是 644，等于把密码明文摊在系统目录里。

装完必须查一次第一行：

```bash
head -1 /etc/systemd/system/watch-tunnel.service   # 必须是 [Unit]
sudo grep -rl '<你的密码>' /etc/systemd /usr/local/bin   # 必须无输出
```

万一中了：`sudo sed -i '1d' <file>` 删掉首行，再 `systemctl daemon-reload`。
（`sed -i '1d'` 比 `sed -i '/密码/d'` 好 —— 后者会把密码写进进程 argv。）

## 五、cpolar 自身还有两处要配

```ini
# /etc/systemd/system/cpolar.service
Restart=always        # 原来是 on-failure：进程正常退出时不重启
RestartSec=10
RestartPreventExitStatus=23   # 保留：23 是「隧道未找到」，别无限重启
```

`Restart=always` 只管「进程真退出」这一路；「进程还在、隧道断了」那一路由
上面的 timer 负责。**两者不能互相替代。**

另外确认开机自启全在：

```bash
systemctl is-enabled cpolar              # enabled
systemctl is-enabled watch-tunnel.timer  # enabled
systemctl --user is-enabled dangerous    # enabled（注意是 user unit，要加 --user）
loginctl show-user lingofstyle -p Linger # Linger=yes（user unit 必需，见 pitfalls）
```

## 六、日志与排查

```bash
sudo tail -50 /var/log/cpolar/watch.log     # 巡检记录（只在异常时写）
sudo tail -50 /var/log/cpolar/access.log    # cpolar 自己的日志
sudo systemctl list-timers watch-tunnel.timer
```

`/var/log/cpolar/` 这一目录**必须存在且 nobody 可写**：
`cpolar.service` 用 `User=nobody` + `-log=/var/log/cpolar/access.log`，
目录不存在时 cpolar 不报错、直接不写日志 —— 事故排查时会以为"什么都没有发生"。
本次事故现场就有 3 天的日志空白，正是这个原因。

```bash
sudo mkdir -p /var/log/cpolar && sudo chown nobody:nogroup /var/log/cpolar
```

排查顺序（从用户视角往里走）：

1. **从另一台机器**（不要在本机）打 `https://.../healthz` —— 本机的 000 不可信；
2. 拿到 502 → 隧道断 → `sudo systemctl restart cpolar`，`tail access.log` 看
   有没有新的 `Tunnel established`；
3. 拿到 000 → 先查本机出网与 DNS，再查 cpolar 云端隧道状态；
4. 本机 8080 也打不开 → 才是 nginx / 后端的问题，跑 `deploy/check-live.sh`。

## 七、这套东西管不到什么

- **cpolar 云端长时间故障**：重启本机代理救不了，只能等或换方案。
- **authtoken 失效 / 账户被封**：日志会是认证失败而不是 EOF，需要人工去官网处理。
- **hairpin 造成的假警报**：本机探测永远有 33% 的 000 噪声，判据只能"扛住"它，
  不可能消除 —— 真要消除就得有一个外部探针。
- **单点问题本身没解决**：公网入口仍然只有 cpolar 一条路，它挂了整站就不可用。
  真正的解法是换自带公网 IP 的服务器，或在前面加一层自建反代 —— 这是架构层的事，
  不在巡检脚本的能力范围内。
