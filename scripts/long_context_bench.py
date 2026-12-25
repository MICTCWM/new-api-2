#!/usr/bin/env python3
"""Linux / Python 3.12+ 仅回环的长上下文实测。每个二进制独立运行，输出一行 JSON。

python3 scripts/long_context_bench.py -c 2 -n 4 .cache/phase9-base/new-api ./new-api
python3 scripts/long_context_bench.py -c 32 --duration 10 --vary --short-every 4 ./new-api

默认余额含预热最多支持 554 次纯长请求。限时模式触及余额上限会标记 balance_limited。
CPU 取正式请求窗口的网关进程时钟差；RSS 取排空前该进程 VmHWM（含预热）。
TTFT 从客户端发起连接到首个非空正文 delta。仅完整成功计入分位数和 RPS。
"""

import argparse
import asyncio
from collections import Counter
from contextlib import asynccontextmanager, closing, suppress
import fcntl
import json
import math
import mmap
import os
from pathlib import Path
import secrets
import signal
import socket
import sqlite3
import struct
import subprocess
import tempfile
import time
from typing import NamedTuple


CACHE = Path(__file__).resolve().parents[1] / '.cache'
HOST = '127.0.0.1'
MODEL = 'gpt-4o-mini'
BALANCE = 5_000_000  # 信任旁路要求用户、令牌余额均严格大于此值。
TRUSTED_BALANCE = 2_000_000_000
# prompt, completion, quota：上游 usage 独立于本地 BPE 和 Chat 格式开销。
BILL = {'long': (120000, 40, 9012), 'short': (120, 40, 21)}
ANSWER = 'hello' + ' hello' * 39


def payload(n):
    message = {'role': 'user', 'content': 'hello' + ' hello' * n}
    return json.dumps(dict(model=MODEL, stream=True, stream_options={'include_usage': True},
                           messages=[message]), separators=(',', ':')).encode()


BODIES = {kind: payload(p) for kind, (p, _, _) in BILL.items()}
VAR_START = BODIES['long'].index(b'hello') + 5
FIXED_WORDS = b' hello' * 20
VAR_END = VAR_START + len(FIXED_WORDS)
VAR_TAIL = memoryview(BODIES['long'])[VAR_END:]
# 固定正文分块直接与已构造的请求比对，避免重新解码或复制 720 KB。
TEXT_TAIL = {kind: memoryview(body)[VAR_END:VAR_START + 6 * BILL[kind][0]]
             for kind, body in BODIES.items()}


def required_balance(args, n):
    short = n // args.short_every if args.short_every else 0
    total = (args.warmup + n - short) * BILL['long'][2] + short * BILL['short'][2]
    # 短请求预扣 floor(500 * 0.075) = 37，结算 21，给在途差额留余量。
    return total + min(short, args.concurrency) * (37 - BILL['short'][2])


def event(text='', stop=None, usage=None):
    choices = [] if usage else [dict(index=0, delta={'content': text}, finish_reason=stop)]
    obj = dict(id='chatcmpl-bench', object='chat.completion.chunk', created=1,
               model=MODEL, choices=choices, usage=usage)
    return b'data: ' + json.dumps(obj).encode() + b'\n\n'


# OpenAI 中继会保留最后一帧用于 usage 判断，立即发两个可见 delta。
FIRST = (b'HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\nConnection: close\r\n\r\n'
         + event('hello') + event(' hello'))
END = {kind: event(' hello' * 38) + event(stop='stop')
       + event(usage=dict(prompt_tokens=p, completion_tokens=c, total_tokens=p + c))
       + b'data: [DONE]\n\n' for kind, (p, c, _) in BILL.items()}


async def headers(reader):
    head = await reader.readuntil(b'\r\n\r\n')
    line, *fields = head[:-4].split(b'\r\n')
    return line, {k.lower(): v.strip() for k, v in (s.split(b':', 1) for s in fields)}


async def read_prompt(reader, size):
    kind = 'long' if size >= 720005 else 'short'
    text_size = 5 + BILL[kind][0] * 6
    if not 0 < size - text_size < 4096:
        raise ValueError('payload length')
    head = await reader.readuntil(b'"content":"')
    rest = size - len(head) - text_size
    if rest <= 0 or await reader.readexactly(5) != b'hello':
        raise ValueError('prompt start')
    words = await reader.readexactly(len(FIXED_WORDS))
    tail = TEXT_TAIL[kind]
    for offset in range(0, len(tail), 65536):
        block = tail[offset:offset + 65536]
        if not (await reader.readexactly(len(block))).startswith(block):
            raise ValueError('prompt tail')
    envelope = json.loads(head + await reader.readexactly(rest))
    if (not isinstance(envelope, dict) or envelope.get('model') != MODEL or envelope.get('stream') is not True or
            envelope.get('messages') != [{'role': 'user', 'content': ''}]):
        raise ValueError('request envelope')
    return kind, words


class Traffic:
    def __init__(self):
        self.token = secrets.token_hex(24)
        self.pending = Counter()
        self.received = self.mismatch = 0

    async def upstream(self, reader, writer):
        try:
            line, h = await headers(reader)
            self.received += 1
            if not line.startswith(b'POST /v1/chat/completions '):
                raise ValueError('path')
            if b'expect' in h:
                writer.write(b'HTTP/1.1 100 Continue\r\n\r\n')
            async with asyncio.timeout(5):
                key = await read_prompt(reader, int(h.get(b'content-length', 0)))
            if not self.pending[key]:
                raise ValueError('unexpected or duplicate prompt')
            self.pending[key] -= 1
            if not self.pending[key]:
                del self.pending[key]
            writer.write(FIRST)
            await writer.drain()
            await asyncio.sleep(1)
            writer.write(END[key[0]])
            await writer.drain()
        except (ValueError, TimeoutError, asyncio.IncompleteReadError, asyncio.LimitOverrunError):
            self.mismatch += 1
            writer.write(b'HTTP/1.1 400 Bad Request\r\nConnection: close\r\n\r\n')
        except ConnectionError:
            pass
        finally:
            writer.close()

    def report(self, expected):
        missing = self.pending.total()
        return dict(ok=self.received == expected and not (missing or self.mismatch),
                    expected=expected, received=self.received, matched=expected - missing,
                    missing=missing, mismatch=self.mismatch)


async def response_chunks(reader, h):
    if h.get(b'transfer-encoding') != b'chunked':
        size = 0
        while data := await reader.read(65536):
            size += len(data)
            yield data
        if size != int(h.get(b'content-length', size)):
            raise ValueError('content-length')
        return
    while True:
        n = int((await reader.readline()).strip(), 16)
        data = await reader.readexactly(n)
        if await reader.readexactly(2) != b'\r\n':
            raise ValueError('chunk')
        if n == 0:
            return
        yield data


async def read_stream(reader, h, kind, started):
    buf, text, stops, usages = b'', '', [], []
    first, done = None, False
    async for data in response_chunks(reader, h):
        *lines, buf = (buf + data).split(b'\n')
        for line in lines:
            line = line.strip()
            if not line or line.startswith(b':'):
                continue
            if done or not line.startswith(b'data:'):
                raise ValueError('SSE')
            if line[5:].strip() == b'[DONE]':
                done = True
                continue
            obj = json.loads(line[5:])
            if 'error' in obj:
                raise ValueError('SSE error')
            for choice in obj['choices']:
                text += choice['delta'].get('content') or ''
                if first is None and text.strip():
                    first = (time.monotonic() - started) * 1000
                if choice.get('finish_reason'):
                    stops.append(choice['finish_reason'])
            if u := obj.get('usage'):
                usages.append((u['prompt_tokens'], u['completion_tokens'], u['total_tokens']))
    p, c, _ = BILL[kind]
    if buf.strip() or not done or text != ANSWER or stops != ['stop'] or usages != [(p, c, p+c)]:
        raise ValueError('incomplete SSE')
    return first


class Sample(NamedTuple):
    kind: str
    outcome: str
    request_id: str = ''
    ttft_ms: float = 0


async def request(port, traffic, kind, number, args):
    body = BODIES[kind]
    words = FIXED_WORDS
    if args.vary and kind == 'long':
        words = b''.join(b' world' if bit == '1' else b' hello' for bit in f'{number:020b}')
    traffic.pending[kind, words] += 1
    started = time.monotonic()
    writer = None
    try:
        async with asyncio.timeout(args.timeout):
            reader, writer = await asyncio.open_connection(HOST, port)
            expect = '' if args.eager else 'Expect: 100-continue\r\n'
            writer.write((f'POST /v1/chat/completions HTTP/1.1\r\nHost: {HOST}:{port}\r\n'
                          f'Authorization: Bearer sk-{traffic.token}\r\nContent-Type: application/json\r\n'
                          f'Content-Length: {len(body)}\r\n{expect}Connection: close\r\n\r\n').encode())
            if not args.eager:
                line, h = await headers(reader)
            if args.eager or line.split()[1] == b'100':
                if words != FIXED_WORDS:
                    writer.write(body[:VAR_START] + words)
                    body = VAR_TAIL
                if args.eager:
                    chunk = 32 * 1024
                    writer.get_extra_info('socket').setsockopt(socket.SOL_SOCKET, socket.SO_SNDBUF, chunk)
                    writer.transport.set_write_buffer_limits(high=chunk)
                    view = memoryview(body)
                    for offset in range(0, len(view), chunk):
                        writer.write(view[offset:offset + chunk])
                        await writer.drain()
                else:
                    writer.write(body)
                    await writer.drain()
                line, h = await headers(reader)
            status = int(line.split()[1])
            if status != 200:
                error = await reader.read()
                if status in (408, 504) or b'long_context_timeout' in error:
                    return Sample(kind, 'gateway_timeout')
                return Sample(kind, f'http_{status}')
            rid = h[b'x-request-id'].decode()
            if not rid or not h[b'content-type'].startswith(b'text/event-stream'):
                raise ValueError('headers')
            return Sample(kind, 'ok', rid, await read_stream(reader, h, kind, started))
    except TimeoutError:
        return Sample(kind, 'client_timeout')
    except (OSError, asyncio.IncompleteReadError, ValueError, LookupError, TypeError, AttributeError) as exc:
        return Sample(kind, type(exc).__name__)
    finally:
        if writer:
            writer.close()


def seed(path, upstream_port, token, balance):
    with closing(sqlite3.connect(path)) as db, db:
        db.execute('PRAGMA journal_mode=WAL')
        db.execute('''INSERT INTO users(id, username, password, role, status, quota, setting)
                      VALUES (101, 'bench', ?, 1, 1, ?, '{}')''', (secrets.token_hex(32), balance))
        db.execute('''INSERT INTO tokens(id, user_id, name, key, status, expired_time, remain_quota, unlimited_quota)
                      VALUES (101, 101, 'bench', ?, 1, -1, ?, 0)''', (token, balance))
        db.execute('''INSERT INTO channels(id, name, type, key, status, models, base_url, channel_info)
                      VALUES (101, 'bench', 1, ?, 1, ?, ?, '{}')''',
                   (secrets.token_hex(24), MODEL, f'http://{HOST}:{upstream_port}'))
        db.execute('''INSERT INTO abilities("group", model, channel_id, enabled)
                      VALUES ('default', ?, 101, 1)''', (MODEL,))


def audit(path, warm, samples, balance):
    success = [s for s in samples if s.outcome == 'ok']
    expected = {s.request_id: s.kind for s in success}
    expected.update({s.request_id: 'warmup' for s in warm})
    n = len(success) + len(warm)
    duplicates = n - len(expected)
    quota = sum(BILL[s.kind][2] for s in warm + success)
    charged = Counter()
    rows = mismatch = 0
    with closing(sqlite3.connect(path.as_uri() + '?mode=ro', uri=True)) as db:
        logs = db.execute('''SELECT request_id, prompt_tokens, completion_tokens, quota,
                             model_name, user_id, token_id, channel_id, is_stream FROM logs WHERE type=2''')
        for rid, p, c, q, model, uid, tid, cid, stream in logs:
            rows += 1
            group = expected.pop(rid, 'unexpected')
            charged[group] += q
            kind = 'long' if group == 'warmup' else group
            if (p, c, q) != BILL.get(kind) or (model, uid, tid, cid, stream) != (MODEL, 101, 101, 101, 1):
                mismatch += 1
        user = db.execute('SELECT quota, used_quota, request_count FROM users WHERE id=101').fetchone()
        token = db.execute('SELECT remain_quota, used_quota FROM tokens WHERE id=101').fetchone()
        channel = db.execute('SELECT used_quota FROM channels WHERE id=101').fetchone()
    ok = (not (duplicates or mismatch or expected) and charged.total() == quota
          and user == (balance - quota, quota, n) and token == user[:2] and channel == (quota,))
    return dict(ok=ok, rows=rows, mismatch=mismatch, missing=len(expected), duplicate_ids=duplicates,
                quota=charged, expected_total=quota, log_total=charged.total(), channel_used=channel[0],
                user_balance=user[0], token_balance=token[0])


def available_mib():
    available = int(Path('/proc/meminfo').read_text().split('MemAvailable:')[1].split()[0]) * 1024
    root = Path('/sys/fs/cgroup')
    for line in Path('/proc/self/cgroup').read_text().splitlines():
        if not line.startswith('0::'):
            continue
        group = root / line[3:].lstrip('/')
        if '..' in group.parts:
            raise RuntimeError('cannot locate cgroup v2 memory limits')
        while True:
            limit = group / 'memory.max'
            if group == root and not limit.exists():
                break
            maximum = limit.read_text().strip()
            if maximum != 'max':
                remaining = int(maximum) - int((group / 'memory.current').read_text())
                available = min(available, remaining)
            if group == root:
                break
            group = group.parent
    return available // (1 << 20)


def memory_guard(proc=None):
    available = available_mib()
    if available < (320 if proc else 640):
        raise RuntimeError(f'memory guard: {available} MiB available')
    if proc:
        if proc.poll() is not None:
            raise RuntimeError(f'gateway exited: {proc.returncode}')
        peak = int(Path(f'/proc/{proc.pid}/status').read_text().split('VmHWM:')[1].split()[0]) / 1024
        if peak > 800:
            raise RuntimeError(f'memory guard: gateway peak RSS {peak} MiB')
        return round(peak, 2)


@asynccontextmanager
async def gateway(binary, work, args):
    memory_guard()
    with socket.socket() as s:
        s.bind((HOST, 0))
        port = s.getsockname()[1]
    env = dict(HOME=str(work), TMPDIR=str(work), PORT=str(port), SESSION_SECRET=secrets.token_hex(32),
               SQLITE_PATH='bench.db?_pragma=busy_timeout(30000)', SQL_MAX_OPEN_CONNS='4',
               GOMAXPROCS='2', GOMEMLIMIT='480MiB', UPDATE_TASK='false', SHUTDOWN_TIMEOUT_SECONDS='10',
               CountToken='true', MEMORY_CACHE_ENABLED='true', BATCH_UPDATE_ENABLED='true', LOG_BATCH_ENABLED='true',
               ADMISSION_ENABLED='true', ADMISSION_MAX_CONCURRENT=str(args.global_slots),
               LONG_CONTEXT_ADMISSION_ENABLED='true',
               LONG_CONTEXT_MAX_CONCURRENT=str(args.admission), LONG_CONTEXT_COUNT_CONCURRENT=str(args.count_slots))
    proc = subprocess.Popen([binary, '--log-dir='], cwd=work, env=env, start_new_session=True,
                            stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.STDOUT)
    try:
        async with asyncio.timeout(30):
            while True:
                memory_guard(proc)
                try:
                    reader, writer = await asyncio.open_connection(HOST, port)
                    break
                except ConnectionRefusedError:
                    await asyncio.sleep(.05)
            try:
                writer.write(b'GET /api/status HTTP/1.1\r\nHost: 127.0.0.1\r\nConnection: close\r\n\r\n')
                if not (await reader.read()).startswith(b'HTTP/1.1 200 '):
                    raise RuntimeError('gateway not ready')
            finally:
                writer.close()
        yield proc, port
    finally:
        if proc.poll() is None:
            proc.terminate()
            try:
                async with asyncio.timeout(75):
                    while proc.poll() is None:
                        await asyncio.sleep(.05)
            finally:
                if proc.poll() is None:
                    proc.kill()
                    proc.wait()
        if proc.returncode:
            raise RuntimeError(f'gateway exit code: {proc.returncode}')


def stats(samples, elapsed):
    counts = Counter(s.outcome for s in samples)
    times = sorted(s.ttft_ms for s in samples if s.outcome == 'ok')
    n = len(times)
    rejected = counts['http_429'] + counts['http_503']
    timeout = counts['client_timeout'] + counts['gateway_timeout']
    return dict(attempts=len(samples), success=n, success_rps=round(n/elapsed, 4),
                ttft_p50_ms=round(times[(n-1)//2], 2) if n else None,
                ttft_p99_ms=round(times[math.ceil(n*.99)-1], 2) if n else None,
                reject_rate=round(rejected/len(samples), 6), timeout_rate=round(timeout/len(samples), 6),
                errors={k: v for k, v in counts.items() if k != 'ok'})


async def measure(proc, port, traffic, args):
    samples = []
    issued = peak_in_flight = 0
    balance_limited = False
    limit = args.requests or 100000

    async def worker():
        nonlocal issued, peak_in_flight, balance_limited
        while issued < limit and time.monotonic() < deadline:
            if required_balance(args, issued + 1) > args.initial_balance:
                balance_limited = True
                break
            issued += 1
            peak_in_flight = max(peak_in_flight, issued - len(samples))
            kind = 'short' if args.short_every and issued % args.short_every == 0 else 'long'
            samples.append(await request(port, traffic, kind, issued + args.warmup, args))

    # Linux MAKE_PROCESS_CPUCLOCK(pid, CPUCLOCK_SCHED)：仅该子进程所有线程的 CPU 时间。
    clock = (~proc.pid << 3) | 2
    cpu = time.clock_gettime(clock)
    start = time.monotonic()
    deadline = start + args.duration if args.duration else math.inf
    load = asyncio.gather(*(worker() for _ in range(min(args.concurrency, limit))))
    try:
        while not load.done():
            memory_guard(proc)
            await asyncio.wait([load], timeout=.05)
    finally:
        if not load.done():
            load.cancel()
        with suppress(asyncio.CancelledError):
            await load
    elapsed = time.monotonic() - start
    cpu = time.clock_gettime(clock) - cpu
    peak = memory_guard(proc)
    if not samples:
        raise RuntimeError('no requests issued; increase duration')
    result = stats(samples, elapsed)
    n = result['success']
    result.update(peak_in_flight=peak_in_flight, balance_limited=balance_limited,
                  elapsed_s=round(elapsed, 4), gateway_cpu_s=round(cpu, 6), peak_rss_mib=peak,
                  cpu_s_per_success=round(cpu/n, 6) if n else None)
    if args.short_every:
        result['by_kind'] = {k: stats(part, elapsed) for k in BILL
                             if (part := [s for s in samples if s.kind == k])}
    return samples, result


async def benchmark(binary, args):
    with binary.open('rb') as f, mmap.mmap(f.fileno(), 0, access=mmap.ACCESS_READ) as image:
        gated = image.find(b'LONG_CONTEXT_ADMISSION_ENABLED') >= 0
        if not gated and args.concurrency > 64:
            if (args.concurrency > 100 or args.global_slots > 64 or
                    image.find(b'ADMISSION_MAX_CONCURRENT') < 0):
                raise RuntimeError('legacy gateway: max 100 clients; >64 requires --global-slots <=64')
    traffic = Traffic()
    with tempfile.TemporaryDirectory(dir=CACHE, prefix='lc-bench-') as tmp:
        work = Path(tmp)
        db = work / 'bench.db'
        async with gateway(binary, work, args):  # 先用被测版本自身迁移空库，再带合成渠道启动内存缓存。
            pass
        async with await asyncio.start_server(traffic.upstream, HOST, 0) as mock:
            seed(db, mock.sockets[0].getsockname()[1], traffic.token, args.initial_balance)
            async with gateway(binary, work, args) as (proc, port):
                warm = []
                for i in range(args.warmup):
                    s = await request(port, traffic, 'long', i, args)
                    if s.outcome != 'ok':
                        raise RuntimeError(f'warmup: {s.outcome}, upstream={traffic.report(i+1)}')
                    warm.append(s)
                samples, result = await measure(proc, port, traffic, args)
        billing = audit(db, warm, samples, args.initial_balance)
    upstream = traffic.report(len(warm) + len(samples))
    ok = billing['ok'] and upstream['ok'] and not result['errors']
    return dict(ok=ok, gate_supported=gated, **result, upstream=upstream, billing=billing)


async def main(args):
    loop = asyncio.get_running_loop()
    loop.add_signal_handler(signal.SIGTERM, asyncio.current_task().cancel)
    binaries = args.binary
    del args.binary
    status = 0
    for binary in binaries:
        try:
            result = await benchmark(binary.resolve(strict=True), args)
        except (RuntimeError, OSError, sqlite3.Error, ValueError) as exc:
            result = dict(ok=False, error=f'{type(exc).__name__}: {exc}')
        print(json.dumps(dict(binary=str(binary), config=vars(args), **result), separators=(',', ':')), flush=True)
        if not result['ok']:
            status = 1
    return status


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument('binary', type=Path, nargs='+')
    parser.add_argument('-c', '--concurrency', type=int, default=2)
    count = parser.add_mutually_exclusive_group()
    count.add_argument('-n', '--requests', type=int, help='正式请求总数，默认 max(4, 并发度)，须 >= 并发度')
    count.add_argument('--duration', type=float, help='发压秒数（受余额及 10 万次上限约束），RPS 分母含在途请求完成时间')
    parser.add_argument('--warmup', type=int, default=1, help='单独串行预热长请求数')
    parser.add_argument('--trusted', action='store_true', help='显式开启高余额信任免预扣，默认 500 万余额含预热')
    parser.add_argument('--global-slots', type=int, default=1500, help='两版普通准入槽；旧版 65..100 并发须指定 <=64')
    parser.add_argument('--timeout', type=float, default=120, help='单次含排队的客户端超时秒数')
    parser.add_argument('--admission', type=int, choices=(16, 32, 64), default=32)
    parser.add_argument('--count-slots', type=int, choices=(1, 2), default=1)
    parser.add_argument('--eager', action='store_true', help='直接分片发送正文，省略 Expect: 100-continue')
    parser.add_argument('--vary', action='store_true', help='逐个长请求等长、等 token 换词')
    parser.add_argument('--short-every', type=int, default=0, help='每 N 次中最后一次改为短请求，默认全长')
    opts = parser.parse_args()
    opts.initial_balance = TRUSTED_BALANCE if opts.trusted else BALANCE
    if opts.duration is None and opts.requests is None:
        opts.requests = max(4, opts.concurrency)
    if not 1 <= opts.global_slots <= 1500:
        parser.error('--global-slots must be 1..1500')
    if opts.requests is not None and opts.requests < opts.concurrency:
        parser.error('-n/--requests must be >= -c/--concurrency')
    if (not 1 <= opts.concurrency <= 500 or not 0 <= opts.warmup <= 100 or opts.short_every < 0
            or not 0 < opts.timeout <= 600 or opts.requests is not None and not 1 <= opts.requests <= 100000
            or opts.duration is not None and not 0 < opts.duration <= 3600):
        parser.error('concurrency 1..500, warmup 0..100, short-every >=0, timeout (0,600], requests 1..100000, duration (0,3600]')
    if required_balance(opts, opts.requests or opts.concurrency) > opts.initial_balance:
        parser.error('insufficient balance including warmup; reduce requests/warmup or use --trusted')
    # main.go 监听 :PORT。网关、驱动、mock 共享独立的仅 lo 网络；隔离失败直接退出。
    try:
        os.unshare(os.CLONE_NEWNET)
        with socket.socket() as sock:
            fcntl.ioctl(sock, 0x8914, struct.pack('16sH22x', b'lo', 1))  # SIOCSIFFLAGS, IFF_UP
    except (AttributeError, OSError) as exc:
        parser.error(f'need Python 3.12+ and private network namespace: {exc}')
    CACHE.mkdir(exist_ok=True)
    try:
        raise SystemExit(asyncio.run(main(opts)))
    except (asyncio.CancelledError, KeyboardInterrupt):
        raise SystemExit('benchmark interrupted')
