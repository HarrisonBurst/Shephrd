import fcntl, json, os, pathlib, pty, select, signal, struct, subprocess, sys, termios, time

import sqlite3

pi, provider, entry = sys.argv[1:]
screen = bytearray()
path = pathlib.Path


def launch():
    screen.clear()
    pid, fd = pty.fork()
    if not pid:
        if os.environ.get('WORKFLOW') == 'watcher':
            launcher = os.environ['SHEPHRD_PI_BIN']
            os.environ['SHEPHRD_PI_BIN'] = str(path.cwd() / 'stale-shephrd')
            os.execv(launcher, [launcher, 'main', 'interactive', '--manual'])
        if pi == 'manual':
            os.execvp('shephrd', ['shephrd', 'main', 'interactive', '--manual'])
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


def tree_workflow():
    def cli(*args, **kwargs):
        return json.loads(subprocess.check_output(['shephrd', *args], **kwargs))

    def check(parent, children):
        running = [parent, *children].count('running')
        active = int(running > 0)
        wait(lambda: [t['execution_state'] for t in cli('task', 'list', '--all')['tasks']] == [parent, *children])
        listed = cli('task', 'list')
        shown = cli('task', 'show', 't_1')
        root, = listed['tasks']
        for task in [root, shown['task']]:
            assert (task['state'], task['task_state'], task['execution_state']) == ('running', 'open', parent)
        assert [t['execution_state'] for t in shown['children']] == children
        view = cli('inbox', 'view', env=dict(os.environ, SHEPHRD_VIEWER_FILE=os.environ['SHEPHRD_PI_PASSIVE_FILE']))
        for snapshot in [listed, view]:
            assert (snapshot['active_trees'], snapshot['unknown_trees']) == (active, 0), snapshot
        assert view['working'] == 1 and view['items'] == []
        assert view['running_agents'] == running and 'running_agents' not in listed
        wait(lambda: f'{running} working'.encode() in screen)
        assert not path('calls').exists()
        print(running, 'working', 'active', active, 'unknown 0 legacy 1')

    for restart in [False, True]:
        with subprocess.Popen(['shephrd', 'daemon']) as daemon:
            try:
                wait(lambda: not cli('task', 'list').get('warnings'))
                if restart:
                    watcher, = watchers()
                    os.kill(watcher, signal.SIGKILL)
                    screen.clear()
                    wait(lambda: len(watchers()) == 1 and watcher not in watchers())
                if not restart:
                    check('running', ['running', 'running'])
                    screen.clear()
                    path('.fakeharness/parent').touch()
                check('idle', ['running', 'running'])
                if not restart:
                    daemon.kill()
                    continue
                screen.clear()
                path('.fakeharness/one').touch()
                check('idle', ['idle', 'running'])
                screen.clear()
                path('.fakeharness/two').touch()
                check('idle', ['idle', 'idle'])
                db = sqlite3.connect('file:.local/state/shephrd/shephrd.db?mode=ro', uri=True)
                assert db.execute('select task, liveness from runs order by task').fetchall() == [(i, 'exited') for i in (1, 2, 3)]
            finally:
                daemon.terminate()


def manual_workflow():
    global pid, fd
    db = sqlite3.connect('file:.local/state/shephrd/shephrd.db?mode=ro', uri=True)
    root = path('.local/share/shephrd/main/manual')

    def scalar(query):
        return db.execute(query).fetchone()[0]

    def effects():
        return (scalar("select count(*) from events where name='task.partial_answer'"),
                scalar("select count(*) from pin_reviews where choice!=''"),
                scalar("select count(*) from inbox_items where state='acked'"))

    send(b'/skill:shephrd DelegateThree\r')
    wait(lambda: b'Retrieved' in screen)
    send(b'KeepChatting\r')
    wait(lambda: b'StreamingStart' in screen and scalar('select ready from manual_pi'))
    send(b'Draft')
    wait(lambda: b'Draft' in screen)
    path('.fakeharness/go').touch()
    wait(lambda: (root / 'work/proposal.ready').exists())
    assert effects() == (0, 0, 0) and b'StreamingEnd' not in screen
    assert b'IndependentLogCount' not in screen
    send(b'Continued')
    wait(lambda: b'DraftContinued' in screen)
    path('finish').touch()
    wait(lambda: b'StreamingEnd' in screen and effects() == (1, 1, 1))
    assert scalar("select count(*) from requests where task=1 and state='open'") == 1
    path('.fakeharness/questions').touch()
    wait(lambda: b'2 waiting on main' in screen)
    send(b'\x1b[17~')
    wait(lambda: b'ApproveAmber' in screen and b'WhichRegion' in screen)
    send(b'\x1b')
    time.sleep(.2)
    send(b'\x15')
    time.sleep(.2)
    pending = inbox()
    assert len(pending) == 2
    old, = watchers()
    send(b'/reload\r')
    wait(lambda: b'2 waiting on main' in screen and old not in watchers())
    assert len(watchers()) == 1
    send(b'/quit\r')
    wait(lambda: not watchers())
    os.close(fd)
    os.waitpid(pid, 0)
    pid, fd = launch()
    wait(lambda: b'2 waiting on main' in screen)
    assert len(watchers()) == 1 and inbox() == pending
    history = (root / 'tui/foreground.jsonl').read_text()
    assert 'KeepChatting' in history and 'Shephrd: main driver' in history
    for marker in ['IndependentLogCount', 'Private advisory', 'ApproveAmber', 'WhichRegion', 'DraftContinued']:
        assert marker not in history and marker not in path('calls').read_text()
    send(b'What happened?\r')
    wait(lambda: len(path('calls').read_text().splitlines()) >= 5)
    calls = path('calls').read_text().splitlines()
    assert len(calls) == 5 and 'IndependentLogCount' in calls[-1] and 'IndependentLogCount' not in calls[-2]
    decision, = json.loads(subprocess.check_output(['shephrd', 'main', 'decisions']))['items']
    assert decision['choice'] == 'partial' and decision['reason'] == 'IndependentLogCount'
    assert decision['action'].startswith('Use report notify for supported interim findings only.')
    assert effects() == (1, 1, 1) and inbox() == pending
    assert len(path('private').read_text().splitlines()) == 1
    print('Manual streaming proposal, draft, one settled partial, two pending decisions, reload/restart and explicit pull')


pid, fd = launch()
try:
    wait(lambda: b'passive.ts' in screen)
    send(b'/shephrd-inbox on\r')
    wait(lambda: b'F6 inbox' in screen)
    if os.environ.get('WORKFLOW') == 'watcher':
        assert len(watchers()) == 1
        send(b'/shephrd persistent on\r')
        wait(lambda: b'Persistent on' in screen)
        print('Manual Pi launched the current watcher despite stale SHEPHRD_PI_BIN')
        sys.exit(0)
    if os.environ.get('WORKFLOW') == 'tree':
        tree_workflow()
        sys.exit(0)
    if pi == 'manual':
        manual_workflow()
        sys.exit(0)
    if os.environ.get('WORKFLOW') in ('persistent', 'interrupted'):
        send(b'/shephrd persistent on\r')
        wait(lambda: b'Persistent on' in screen)
        send(b'/skill:shephrd DelegatePair\r')
        wait(lambda: b'StreamingStart' in screen)
        send(b'Draft')
        path('.fakeharness/go').touch()
        wait(lambda: b'1 unread' in screen)
        assert len(path('calls').read_text().splitlines()) == 2
        path('finish').touch()
        if os.environ['WORKFLOW'] == 'interrupted':
            db = sqlite3.connect('file:.local/state/shephrd/shephrd.db?mode=ro', uri=True)
            outcomes = []
            for phase in ('before', 'after'):
                wait(lambda: path(phase).exists())
                send(b'ChatNow\r')
                wait(lambda: b'Retrieved' in screen and not inbox())
                wait(lambda: b'unconfirmed' in screen or db.execute("SELECT count(*) FROM inbox_items WHERE read_rev != ''").fetchone()[0] > len(outcomes))
                outcomes.append((phase, b'unconfirmed' in screen, db.execute("SELECT state, read_rev FROM inbox_items ORDER BY id DESC LIMIT 1").fetchone()))
                path('.fakeharness/next').touch()
            assert all(not warning and state == 'acked' and rev for _, warning, (state, rev) in outcomes), outcomes
            sys.exit(0)
        wait(lambda: b'Started verification.' in screen)
        path('.fakeharness/next').touch()
        wait(lambda: b'Verification passed.' in screen and not inbox())
        db = sqlite3.connect('file:.local/state/shephrd/shephrd.db?mode=ro', uri=True)
        wait(lambda: db.execute("SELECT count(*) FROM inbox_items WHERE read_rev != ''").fetchone()[0] == 2)
        assert b'QuartzPassed' not in screen and b'AmberVerified' not in screen
        assert b'UTC' in screen and screen.index(b'Started verification.') < screen.index(b'Verification passed.')
        assert len(path('calls').read_text().splitlines()) == 6
        send(b'Continued')
        wait(lambda: b'DraftContinued' in screen)
        print('Two unattended main turns with tools, full hidden reports, compact headers, ACK then read, draft preserved')
        sys.exit(0)
    send(b'/skill:shephrd DelegatePair\r')
    wait(lambda: b'StreamingStart' in screen)
    send(b'Draft')
    wait(lambda: b'Draft' in screen)
    path('.fakeharness/go').touch()
    if os.environ['WORKFLOW'] == 'resolution':
        wait(lambda: b'1 unread' in screen and len(inbox()) == 2)
    else:
        wait(lambda: b'1 waiting on main' in screen and b'1 unread' in screen)
    q = next(item for item in inbox() if item['task'] == 't_2')
    subprocess.check_output(['shephrd', 'task', 'escalate', 't_2', str(q['question']), '--rev', q['rev']])
    wait(lambda: b'1 awaiting you' in screen)
    assert b'QuartzPassed' not in screen and b'ApproveAmber' not in screen
    send(b'\x1b[17~')
    wait(lambda: b'ApproveAmber' in screen and b'QuartzPassed' in screen)
    if os.environ['WORKFLOW'] == 'resolution':
        question = next(item for item in inbox() if item['task'] == 't_2')
        subprocess.check_output(['shephrd', 'task', 'send', 't_2', 'Approved', '--reply-to', str(question['question']), '--rev', question['rev']])
        env = dict(os.environ, SHEPHRD_VIEWER_FILE=os.environ['SHEPHRD_PI_PASSIVE_FILE'])
        view = json.loads(subprocess.check_output(['shephrd', 'inbox', 'view'], env=env))
        answered = next(item for item in view['items'] if item['id'] == question['id'])
        assert answered['decision'] == 'answered' and not answered['unread'], answered
        assert any(item['task'] == 't_1' and item['unread'] for item in view['items'])
        sys.exit(0)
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
