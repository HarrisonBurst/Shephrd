import fcntl, json, os, pathlib, pty, select, signal, struct, subprocess, sys, termios, time

pi, provider, entry = sys.argv[1:]
screen = bytearray()
path = pathlib.Path


def launch():
    screen.clear()
    pid, fd = pty.fork()
    if not pid:
        os.execv(pi, [pi, '-e', provider, '-e', entry, '--skill', 'SKILL.md', '--model', 'fixture/local', '--session', 'chat.jsonl'])
    fcntl.ioctl(fd, termios.TIOCSWINSZ, struct.pack('HHHH', 45, 150, 0, 0))
    return pid, fd


def wait(check):
    deadline = time.monotonic() + 15
    while not check():
        if time.monotonic() > deadline:
            raise RuntimeError('timeout')
        if select.select([fd], [], [], .05)[0]:
            chunk = os.read(fd, 65536)
            assert chunk
            screen.extend(chunk)


def send(keys):
    screen.clear()
    os.write(fd, keys)


def watchers():
    lines = subprocess.check_output(['ps', '-axww', '-o', 'pid=,command='], text=True, errors='replace')
    command = os.environ['SHEPHRD_PI_BIN'] + ' inbox view --watch'
    return [int(line.split()[0]) for line in lines.splitlines() if line.split(maxsplit=1)[-1] == command]


def inbox():
    return json.loads(subprocess.check_output(['shephrd', 'inbox']))['items']


pid, fd = launch()
try:
    wait(lambda: b'passive.ts' in screen)
    send(b'/shephrd-inbox on\r')
    wait(lambda: b'F6 inbox' in screen)
    send(b'/skill:shephrd DelegatePair\r')
    wait(lambda: b'StreamingStart' in screen)
    send(b'Draft')
    wait(lambda: b'Draft' in screen)
    path('.fakeharness/go').touch()
    wait(lambda: b'1 awaiting you' in screen and b'1 unread' in screen)
    assert b'QuartzPassed' not in screen and b'ApproveAmber' not in screen
    send(b'\x1b[17~')
    wait(lambda: b'ApproveAmber' in screen and b'QuartzPassed' in screen)
    send(b'\x1b')
    time.sleep(.2)
    send(b'Continued')
    wait(lambda: b'DraftContinued' in screen)
    path('finish').touch()
    wait(lambda: b'StreamingEnd' in screen)
    send(b'\x15')
    time.sleep(.2)
    pending = inbox()
    assert len(pending) == 2
    watcher, = watchers()
    os.kill(watcher, signal.SIGKILL)
    screen.clear()
    wait(lambda: b'1 awaiting you' in screen and b'1 unread' in screen)
    assert len(watchers()) == 1 and watcher not in watchers()
    old = watchers()
    send(b'/reload\r')
    wait(lambda: watchers() != old)
    wait(lambda: b'1 awaiting you' in screen and b'1 unread' in screen)
    assert len(watchers()) == 1
    send(b'/quit\r')
    wait(lambda: not watchers())
    os.close(fd)
    os.waitpid(pid, 0)
    pid = None
    pid, fd = launch()
    wait(lambda: b'1 awaiting you' in screen and b'1 unread' in screen)
    assert len(watchers()) == 1 and inbox() == pending
    assert len(path('calls').read_text().splitlines()) == 2
    history = path('chat.jsonl').read_text()
    assert 'QuartzPassed' not in history and 'ApproveAmber' not in history
    send(b'What happened?\r')
    wait(lambda: b'Retrieved' in screen)
    calls = path('calls').read_text().splitlines()
    assert len(calls) == 4 and 'Shephrd: main driver' in calls[0]
    for marker in ['QuartzPassed', 'ApproveAmber']:
        assert marker in calls[-1] and marker not in ''.join(calls[:-1])
    assert inbox() == pending
    result = next(item for item in pending if item['task'] == 't_1')
    question = next(item for item in pending if item['task'] == 't_2')
    subprocess.check_output(result['next']['ack'])
    assert inbox() == [question]
    old = watchers()
    send(b'/reload\r')
    wait(lambda: watchers() != old)
    wait(lambda: b'1 awaiting you' in screen and len(watchers()) == 1)
    assert inbox() == [question] and path('calls').read_text().splitlines() == calls
    print('Two drivers, streaming draft + F6, reconnect, reload, restart, explicit reads, result ACK only; approval pending')
except Exception:
    print(screen[-200:], watchers())
    if path('calls').exists():
        print(path('calls').read_text()[-700:])
    raise
finally:
    if pid:
        for watcher in watchers():
            try:
                os.kill(watcher, signal.SIGKILL)
            except ProcessLookupError:
                pass
        os.killpg(pid, signal.SIGKILL)
        os.close(fd)
        os.waitpid(pid, 0)
