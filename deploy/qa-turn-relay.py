#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""TURN 中继可用性体检 —— 回答一个只有公网能回答的问题。

## 为什么必须单独有这一步

v0.41.0 把通话的媒体层接通了，中继地址下发也配好了（coturn + use-auth-secret）。
但「配置写对了」和「4G 下真能打通」之间还横着三道关，每一道都能让现象长得一样
——「能接通，但没声音，过一会儿自己挂断」：

  1. 3478 上没人监听（配置错了 / 服务没起来）
  2. 3478 通了，但**没有鉴权**（`chmod 600` 那次事故：服务以 turnserver 用户
     运行读不到配置文件，用默认参数起来 → 开放中继。两次「绿」都是假的：
     STUN Binding 成功本来就不需要鉴权；Allocate 成功是因为鉴权根本没开）
  3. 鉴权通了、Allocate 通了，但**中继端口段（默认 49152–65535 UDP）被安全组
     挡着** —— Allocation 照旧会成功（那是控制通道的事），可对端发给中继地址的
     包进不来，媒体永远打不通。这一步只能在**外网**测，在本机 loopback 测
     一定过，所以最容易被漏掉。

本脚本把三道关一起过，任何一道红都直接给出病因，而不是只说「连不上」。

## 用法

    ./deploy/qa-turn-relay.py --host "$DANGEROUS_TURN_HOST" --secret "$DANGEROUS_TURN_SECRET"
    ./deploy/qa-turn-relay.py --host "<TURN 服务器地址>" --secret ... --realm "<TURN realm>"

    --skip-permission   只验 Allocate，不做「对端→中继」回注（快速冒烟）

退出码：0 全绿；1 有红。

## 实现说明（刻意不用第三方库）

本仓库对「零新依赖」是硬约束，且这一步要在**客户端的机器上**也能跑（用户在
自己电脑上就能自查「是不是服务器的问题」）。STUN/TURN 的报文格式只有 20 字节头
+ TLV，用标准库拼得出来，比装 aiortc 便宜得多。

密码算法与服务端 `server/internal/avcall/turn.go::turnCredential` 必须逐字一致：

    username   = "<过期unix秒>:<accountID>"
    credential = base64(HMAC-SHA1(secret, username))

🔴 base64 **带 padding**。去掉 padding 会让大约 1/8 的凭证随机校验失败 ——
表现为「有的人能打通、有的人打不通」，是最难查的一种。
"""

from __future__ import annotations

import argparse
import base64
import hashlib
import hmac
import os
import random
import socket
import struct
import sys
import time

MAGIC = 0x2112A442

# ── 方法编号（RFC 5766 / 5389）─────────────────────────────────────────
METHOD_ALLOCATE = 0x003
METHOD_CREATE_PERMISSION = 0x008
METHOD_SEND = 0x006
METHOD_DATA = 0x007

# ── 属性类型 ──────────────────────────────────────────────────────────
ATTR_USERNAME = 0x0006
ATTR_MESSAGE_INTEGRITY = 0x0008
ATTR_ERROR_CODE = 0x0009
ATTR_REALM = 0x0014
ATTR_NONCE = 0x0015
ATTR_XOR_RELAYED_ADDRESS = 0x0016
ATTR_DATA = 0x0013
ATTR_XOR_PEER_ADDRESS = 0x0012
ATTR_REQUESTED_TRANSPORT = 0x0019
ATTR_SOFTWARE = 0x8022

CLASS_REQUEST = 0b00
CLASS_INDICATION = 0b01
CLASS_SUCCESS = 0b10
CLASS_ERROR = 0b11


def msg_type(method: int, klass: int) -> int:
    return (method & 0x0FFF) | ((klass & 0x01) << 4) | ((klass & 0x02) << 7)


def new_txid() -> bytes:
    return bytes(random.getrandbits(8) for _ in range(12))


def pad4(data: bytes) -> bytes:
    rem = len(data) % 4
    return data + (b"\x00" * (4 - rem) if rem else b"")


def attr(kind: int, value: bytes) -> bytes:
    return struct.pack("!HH", kind, len(value)) + pad4(value)


def build(
    method: int,
    klass: int,
    attrs: list[bytes],
    txid: bytes,
    integrity_key: bytes | None = None,
) -> bytes:
    """拼一条 STUN 消息；给了 integrity_key 就在末尾附 MESSAGE-INTEGRITY。

    🔴 MESSAGE-INTEGRITY 的算法有个容易写错的细节：HMAC 是算在
    「**把 length 字段改成已包含 MI 属性**」的那版报文上的，而不是算在
    没改 length 的原报文上。写错的表现是服务器一律回 401 —— 而 401 长得
    跟「没带凭证」一模一样，于是会去怀疑密码，其实密码是对的。
    """
    body = b"".join(attrs)
    if integrity_key is not None:
        body_with_mi_len = len(body) + 24  # MI 属性 = 4 字节头 + 20 字节 HMAC-SHA1
        head = struct.pack("!HHI", msg_type(method, klass), body_with_mi_len, MAGIC) + txid
        digest = hmac.new(integrity_key, head + body, hashlib.sha1).digest()
        body = body + attr(ATTR_MESSAGE_INTEGRITY, digest)
    header = struct.pack("!HHI", msg_type(method, klass), len(body), MAGIC) + txid
    return header + body


def parse(pkt: bytes) -> tuple[int, list[tuple[int, bytes]]]:
    if len(pkt) < 20:
        raise ValueError("报文太短，不是 STUN")
    mtype, length, magic = struct.unpack("!HHI", pkt[:8])
    if magic != MAGIC:
        raise ValueError("magic cookie 不对，可能不是 STUN 响应")
    body = pkt[20 : 20 + length]
    out: list[tuple[int, bytes]] = []
    i = 0
    while i + 4 <= len(body):
        kind, blen = struct.unpack("!HH", body[i : i + 4])
        val = body[i + 4 : i + 4 + blen]
        out.append((kind, val))
        i += 4 + blen + ((4 - blen % 4) % 4)
    return mtype, out


def first(attrs: list[tuple[int, bytes]], kind: int) -> bytes | None:
    for k, v in attrs:
        if k == kind:
            return v
    return None


def error_code(attrs: list[tuple[int, bytes]]) -> tuple[int, str] | None:
    v = first(attrs, ATTR_ERROR_CODE)
    if v is None or len(v) < 4:
        return None
    # 前 2 字节保留，第 3 字节高 3 位是 class、低 5 位与第 4 字节合成 number
    number = (v[2] & 0x07) * 100 + v[3]
    return number, v[4:].decode("utf-8", "replace")


def xor_addr(val: bytes) -> tuple[str, int]:
    """解 XOR-MAPPED / XOR-RELAYED / XOR-PEER-ADDRESS（只看 IPv4）。"""
    family = val[1]
    xport = struct.unpack("!H", val[2:4])[0]
    port = xport ^ (MAGIC >> 16)
    if family != 0x01:
        raise ValueError(f"本脚本只解 IPv4，实际 family=0x{family:02x}")
    raw = struct.unpack("!I", val[4:8])[0] ^ MAGIC
    ip = socket.inet_ntoa(struct.pack("!I", raw))
    return ip, port


def xor_addr_bytes(ip: str, port: int) -> bytes:
    return b"\x00\x01" + struct.pack("!H", port ^ (MAGIC >> 16)) + struct.pack(
        "!I", struct.unpack("!I", socket.inet_aton(ip))[0] ^ MAGIC
    )


class Turn:
    def __init__(self, host: str, port: int, timeout: float):
        self.addr = (host, port)
        self.sock = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
        self.sock.settimeout(timeout)

    def call(self, method: int, attrs: list[bytes], key: bytes | None, tries: int = 3):
        """发一条 request，等对应的 response（按 txid 过滤，忽略 indication）。"""
        want = (msg_type(method, CLASS_SUCCESS), msg_type(method, CLASS_ERROR))
        last_err: Exception | None = None
        for _ in range(tries):
            txid = new_txid()
            pkt = build(method, CLASS_REQUEST, attrs, txid, key)
            try:
                self.sock.sendto(pkt, self.addr)
            except OSError as e:  # UDP 上 sendto 很少失败，但 ICMP 端口不可达会在这里冒
                last_err = e
                continue
            deadline = time.monotonic() + 2.0
            while time.monotonic() < deadline:
                try:
                    data, _ = self.sock.recvfrom(4096)
                except socket.timeout:
                    break
                except OSError as e:
                    last_err = e
                    break
                if data[:8][4:8] != struct.pack("!I", MAGIC):
                    continue  # 不是 STUN（比如某个对端发来的垃圾）
                if data[8:20] != txid:
                    continue  # 不是我们这条的响应
                mtype, attrs_out = parse(data)
                if mtype in want:
                    return mtype, attrs_out
            last_err = last_err or TimeoutError("等响应超时")
        raise TimeoutError(f"method=0x{method:03x} 三次都没等到响应：{last_err}")

    def close(self) -> None:
        self.sock.close()


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("--host", required=True, help="TURN 主机名或 IP")
    ap.add_argument("--port", type=int, default=3478)
    ap.add_argument("--secret", default=os.environ.get("DANGEROUS_TURN_SECRET", ""),
                    help="与服务器 DANGEROUS_TURN_SECRET 同一把（也可用环境变量）")
    ap.add_argument("--account", type=int, default=1, help="拼进 username 的 accountID")
    ap.add_argument("--realm", default="", help="留空则用服务器 401 里返回的 realm")
    ap.add_argument("--timeout", type=float, default=3.0)
    ap.add_argument("--skip-permission", action="store_true")
    args = ap.parse_args()

    if not args.secret:
        print("🔴 缺少 --secret（或环境变量 DANGEROUS_TURN_SECRET）", file=sys.stderr)
        return 1

    fails: list[str] = []

    def ok(msg: str) -> None:
        print(f"  ✓ {msg}")

    def bad(msg: str, why: str) -> None:
        print(f"  🔴 {msg}")
        print(f"     → {why}")
        fails.append(msg)

    print(f"=== TURN 中继体检：{args.host}:{args.port} ===")

    t = Turn(args.host, args.port, args.timeout)
    try:
        # ── 第 1 关：3478 上有人，且**要求鉴权** ──────────────────────
        try:
            mtype, attrs = t.call(
                METHOD_ALLOCATE, [attr(ATTR_REQUESTED_TRANSPORT, b"\x11\x00\x00\x00")], None
            )
        except TimeoutError as e:
            bad("3478 无响应", f"服务没起来 / 安全组挡了 UDP {args.port} / 主机名解析错。{e}")
            return 1

        if mtype == msg_type(METHOD_ALLOCATE, CLASS_SUCCESS):
            bad(
                "Server 不要求鉴权 —— 这是个**开放中继**",
                "任何人都能拿你的机器转发流量。九成是配置文件服务读不到（权限 600 那次）"
                "或 use-auth-secret 没生效。查 `journalctl -u coturn` 首行的 realm。",
            )
            return 1

        err = error_code(attrs)
        if not err or err[0] != 401:
            bad("无凭证 Allocate 的响应不是 401", f"实际 {err}；期望 401（0x0113）")
            return 1
        realm = (first(attrs, ATTR_REALM) or b"").decode()
        nonce = first(attrs, ATTR_NONCE) or b""
        ok(f"要求鉴权（401），realm={realm or '(空)'}")

        if not realm:
            bad("401 里 realm 为空", "coturn 的 realm= 没生效，客户端凭证一定校验不过")
            return 1
        use_realm = args.realm or realm

        # ── 第 2 关：用服务端同一套算法现算凭证，Allocate 必须成功 ─────
        expiry = int(time.time()) + 600
        username = f"{expiry}:{args.account}"
        credential = base64.b64encode(
            hmac.new(args.secret.encode(), username.encode(), hashlib.sha1).digest()
        ).decode()
        integrity_key = hashlib.md5(
            f"{username}:{use_realm}:{credential}".encode()
        ).digest()

        try:
            mtype, attrs = t.call(
                METHOD_ALLOCATE,
                [
                    attr(ATTR_REQUESTED_TRANSPORT, b"\x11\x00\x00\x00"),
                    attr(ATTR_USERNAME, username.encode()),
                    attr(ATTR_REALM, use_realm.encode()),
                    attr(ATTR_NONCE, nonce),
                    attr(ATTR_SOFTWARE, b"dangerous-qa-turn"),
                ],
                integrity_key,
            )
        except TimeoutError as e:
            bad("带凭证 Allocate 无响应", f"{e}")
            return 1

        if mtype != msg_type(METHOD_ALLOCATE, CLASS_SUCCESS):
            err = error_code(attrs)
            bad(
                f"带凭证 Allocate 失败：{err}",
                "401 → secret 与服务端不一致；438 → nonce 过期（重试一次通常就好）；"
                "403 → realm 不对。",
            )
            return 1

        relayed = first(attrs, ATTR_XOR_RELAYED_ADDRESS)
        if relayed is None:
            bad("Allocate 成功但没给 XOR-RELAYED-ADDRESS", "中继地址都拿不到，媒体无从谈起")
            return 1
        rip, rport = xor_addr(relayed)
        ok(f"Allocate 成功，中继地址 {rip}:{rport}")

        if args.skip_permission:
            print("\n（--skip-permission：跳过「对端→中继」回注测试）")
        else:
            # ── 第 3 关：对端发包到中继地址，能不能穿回来 ─────────────
            # CreatePermission 是必须的：RFC 5766 规定没有授权的 peer 发来的
            # 数据服务器不许转发。不做这一步会一直收到「什么都没有」，
            # 然后误判成「安全组挡了」。
            # peer 要绑到哪、用哪个地址去申请权限，是这一步最容易写歪的地方。
            #
            # 不能 `peer.bind((公网IP, 0))` —— 公网 IP 不在本机网卡上（本机在 NAT
            # 后面），会直接 EADDRNOTAVAIL。而 Permission 在 RFC 5766 里是**按 IP**
            # 授权的、不区分端口，所以正确的做法是：
            #   · peer 绑 0.0.0.0 随便拿个端口（出网时源 IP 与 Allocation 相同）；
            #   · 申请权限时用 **XOR-MAPPED-ADDRESS** 那个地址 —— 那正是 TURN 服务器
            #     眼里的「我们」，也就是它将来会用来比对 peer 源地址的值。
            peer = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
            peer.bind(("0.0.0.0", 0))
            _local_ip, local_port = peer.getsockname()[0], peer.getsockname()[1]
            mapped = first(attrs, 0x0020)  # XOR-MAPPED-ADDRESS
            if not mapped:
                bad("Allocate 响应里没有 XOR-MAPPED-ADDRESS", "拿不到服务器眼里的自己，权限申请会写歪")
                peer.close()
                return 1
            peer_ip, peer_port = xor_addr(mapped)
            if peer_ip in ("0.0.0.0", "") or local_port == 0:
                bad("拿不到可用的本机地址", f"XOR-MAPPED={peer_ip}，本地端口={local_port}")
                peer.close()
                return 1
            try:
                mtype, _ = t.call(
                    METHOD_CREATE_PERMISSION,
                    [
                        attr(ATTR_XOR_PEER_ADDRESS, xor_addr_bytes(peer_ip, peer_port)),
                        attr(ATTR_USERNAME, username.encode()),
                        attr(ATTR_REALM, use_realm.encode()),
                        attr(ATTR_NONCE, nonce),
                    ],
                    integrity_key,
                )
                if mtype != msg_type(METHOD_CREATE_PERMISSION, CLASS_SUCCESS):
                    bad("CreatePermission 失败", "拿不到 peer 权限，回注测试无法进行")
                else:
                    ok(f"CreatePermission 成功（放行 peer {peer_ip}:{peer_port}）")

                    marker = b"dangerous-turn-probe-" + os.urandom(4).hex().encode()
                    # ponytail 的目标是中继地址，不是服务器的 3478
                    peer.sendto(marker, (rip, rport))

                    t.sock.settimeout(args.timeout)
                    got = None
                    deadline = time.monotonic() + args.timeout
                    while time.monotonic() < deadline:
                        try:
                            data, _ = t.sock.recvfrom(4096)
                        except socket.timeout:
                            break
                        mtype_in, attrs_in = parse(data)
                        if mtype_in != msg_type(METHOD_DATA, CLASS_INDICATION):
                            continue
                        payload = first(attrs_in, ATTR_DATA) or b""
                        if payload == marker:
                            got = payload
                            break

                    if got:
                        ok("对端 → 中继地址 → 客户端 全链路通了")
                        print(
                            f"     中继端口 {rport} 在公网可达。"
                            "4G / 跨运营商通话可以走 TURN。"
                        )
                    else:
                        bad(
                            f"对端发包到中继地址 {rip}:{rport}，客户端没收到",
                            "Allocation 成功但媒体面不通。最常见原因是**安全组只放行了 "
                            "3478，没放行中继端口段**（coturn 默认 49152–65535/UDP）。"
                            "另一个可能是 external-ip 填错、或机器在 NAT 后面而没配 "
                            "relay-ip。",
                        )
            finally:
                peer.close()
    finally:
        t.close()

    print()
    if fails:
        print(f"有 {len(fails)} 项红。中继这条路现在**不能**用来兜底。")
        return 1
    print("全绿：中继可以用来兜底跨网通话。")
    return 0


if __name__ == "__main__":
    sys.exit(main())
