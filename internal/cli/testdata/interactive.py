import fcntl, json, os, pathlib, pty, select, signal, sqlite3, struct, subprocess, sys, termios, time

binary, mode, artifact, lookup = sys.argv[1:]
home = pathlib.Path.home()
turn = home / '.local/share/shephrd/main/2'
if mode == 'tui-persistent':
    turn = turn.parent / '1'
manual = mode.startswith('tui-local')
if manual:
    turn = turn.parent / 'manual/work'
db = sqlite3.connect('file:' + str(home / '.local/state/shephrd/shephrd.db') + '?mode=ro', uri=True)

def scalar(sql):
    if manual:
        sql = sql.replace('main_coordinator', 'manual_pi')
    return db.execute(sql).fetchone()[0]

def effects():
    return (scalar(f"select count(*) from events where name='task.{lookup}_answer'"),
            scalar("select count(*) from pin_reviews where choice!=''"),
            scalar("select count(*) from inbox_items i join pin_reviews p on i.event=p.event where i.state='acked'"))

def launch():
    pid, fd = pty.fork()
    if not pid:
        os.execv(binary, [binary, 'main', 'interactive'] + (['--manual'] if manual else []))
    fcntl.ioctl(fd, termios.TIOCSWINSZ, struct.pack('HHHH', 40, 120, 0, 0))
    return pid, fd

pid, fd = launch()
screen = bytearray()

def wait(check):
    deadline = time.monotonic() + 10
    while not check():
        if time.monotonic() > deadline:
            raise RuntimeError('timeout')
        if select.select([fd] if pid else [], [], [], .05)[0]:
            chunk = os.read(fd, 65536)
            assert chunk
            screen.extend(chunk)

try:
    if mode == 'tui-manual':
        wait(lambda: b'interactive_unavailable' in screen)
        assert not scalar('select ready from main_coordinator')
        assert not scalar('select count(*) from pin_reviews')
        _, status = os.waitpid(pid, 0)
        pid = None
        assert os.waitstatus_to_exitcode(status) != 0
        sys.exit(0)
    wait(lambda: b'observer.ts' in screen)
    os.write(fd, ('Foreground marker '+mode+'\r').encode())
    wait(lambda: b'Foreground ready' in screen)
    if mode == 'tui-local':
        os.write(fd, b'ManualDelegate\r')
        wait(lambda: (home / 'delegated').exists())
        assert scalar('select count(*) from tasks') == 4
    if mode == 'tui-local-stale-delayed':
        os.write(fd, b'DelayRequest\r')
        wait(lambda: (home / 'delay').exists())
        subprocess.check_call([binary, 'surface', 'submit', '--thread', 'room', 'Stop', '--as', 'surface:larry'])
        subprocess.check_call([binary, 'main', 'reply', '1', 'Handled locally'])
        screen.clear()
        (home / 'resume').touch()
        wait(lambda: b'Foreground ready' in screen)
        (home / '.fakeharness/go').touch()
        wait(lambda: 'pin_unavailable' in (home / '.fakeharness/calls.jsonl').read_text() or scalar('select count(*) from pin_reviews'))
        assert not scalar('select count(*) from pin_reviews'), 'delayed stale review admitted'
        sys.exit(0)
    os.write(fd, b'ActiveRequest\r')
    wait(lambda: b'VisibleStart' in screen)
    wait(lambda: scalar('select ready from main_coordinator'))
    if mode == 'tui-idle':
        (home / 'finish').touch()
        wait(lambda: b'VisibleEnd' in screen)
    stale = mode.startswith('tui-local-stale')
    if stale:
        ids = [2, 1] if mode.endswith('-reverse') else [1]
        for i in range(len(ids)):
            subprocess.check_call([binary, 'surface', 'submit', '--thread', 'room', f'Stop {i}', '--as', 'surface:larry'])
        for i in ids:
            subprocess.check_call([binary, 'main', 'reply', str(i), 'Handled locally'])
    (home / '.fakeharness/go').touch()
    if stale:
        calls = home / '.fakeharness/calls.jsonl'
        wait(lambda: 'pin_unavailable' in calls.read_text() or (turn / 'proposal.ready').exists())
        (home / 'finish').touch()
        wait(lambda: b'VisibleEnd' in screen and not (turn / 'proposal.ready').exists())
        assert effects() == (0, 0, 0), effects()
        assert 'pin_unavailable' in calls.read_text()
        assert not scalar('select count(*) from pin_reviews')
        assert not scalar('select ready from manual_pi')
        os.write(fd, b'FreshSubmission\r')
        wait(lambda: scalar('select ready from manual_pi'))
        sys.exit(0)
    if mode == 'tui-inflight':
        wait(lambda: 'Private advisory' in (home / 'reviews').read_text())
        assert (turn / 'session.jsonl').is_file()
        assert list((turn.parent / 'tui').rglob('*.jsonl')) == [turn.parent / 'tui/foreground.jsonl']
    elif mode != 'tui-idle':
        wait(lambda: (turn / 'proposal.ready').exists())
        assert effects() == (0, 0, 0) and b'VisibleEnd' not in screen
        assert scalar('select count(*) from pin_reviews where claimed=(select turn from main_coordinator)') == 1
        print('foreground started; proposal ready; zero effects')
    if manual:
        if mode == 'tui-local-register':
            subprocess.check_call([binary, 'main', 'start'])
            assert scalar('select state from manual_pi') == 'invalid'
        if mode in ('tui-local-second', 'tui-local-register'):
            other, terminal = launch()
            try:
                assert select.select([terminal], [], [], 5)[0]
                assert b'interactive_unavailable' in os.read(terminal, 65536)
                assert os.waitpid(other, 0)[1] != 0
            finally:
                os.close(terminal)
            assert scalar('select state from manual_pi') == 'invalid'
        if mode == 'tui-local-crash':
            os.killpg(pid, signal.SIGKILL)
        else:
            (home / 'finish').touch()
            wait(lambda: b'VisibleEnd' in screen)
            wait(lambda: not (turn / 'proposal.ready').exists())
            os.write(fd, b'/quit\r')
            wait(lambda: scalar('select count(*) from manual_pi') == 0)
        os.waitpid(pid, 0)
        os.close(fd)
        pid = None
        expected = (1, 1, 1) if mode == 'tui-local' else (0, 0, 0)
        assert effects() == expected
        if mode != 'tui-local':
            assert scalar("select count(*) from inbox_items i join pin_reviews p on i.event=p.event where i.state='pending'") == 1
        if mode != 'tui-local-register':
            screen.clear()
            pid, fd = launch()
            wait(lambda: b'observer.ts' in screen)
            os.write(fd, b'AfterRestart\r')
            wait(lambda: 'AfterRestart' in (home / 'reviews').read_text())
            assert effects() == expected
            assert scalar('select count(*) from pin_reviews') == 1
            assert (home / 'reviews').read_text().count('Private advisory') == 1
        sys.exit(0)
    if mode == 'tui-disconnect':
        os.killpg(pid, signal.SIGKILL)
        os.close(fd)
        os.waitpid(pid, 0)
        pid = None
        wait(lambda: scalar("select state from main_coordinator") == 'held')
        subprocess.check_call([binary,'main','recover','--evidence','isolated TUI exited'])
    else:
        if mode == 'tui':
            os.write(fd, b'UnsubmittedDraft')
            wait(lambda: b'UnsubmittedDraft' in screen)
        if mode in ('tui-switch', 'tui-steer', 'tui-inflight'):
            os.write(fd, b'/new\r' if mode == 'tui-switch' else b'StopRequest\r')
            wait(lambda: not scalar('select ready from main_coordinator'))
        if mode == 'tui-approval':
            (home / '.fakeharness/again').touch()
            wait(lambda: scalar("select count(*) from requests where task=2 and state='asked'"))
        (home / 'finish').touch()
        if mode == 'tui-inflight':
            assert not (turn / 'session.jsonl').exists()
        if mode != 'tui-switch':
            wait(lambda: b'VisibleEnd' in screen)
            wait(lambda: not scalar('select item from main_coordinator'))
        if mode in ('tui', 'tui-idle', 'tui-persistent'):
            wait(lambda: effects() == (1, 1, 1))
            assert scalar(f"select json_extract(data,'$.body') from events where name='task.{lookup}_answer' and task=2") == artifact
            assert json.loads(subprocess.check_output([binary,'main','decisions']))['items'][0]['action'] == artifact
            history = (turn.parent / 'tui/foreground.jsonl').read_text()
            assert 'Private advisory' not in history and 'Existing report only' not in history
            assert b'Existing report only' not in screen and b'Private advisory' not in screen
            reviews = (home / 'reviews').read_text().splitlines()
            private = [line for line in reviews if 'Private advisory' in line]
            assert len(private) == 1 and 'ActiveRequest' in private[0] and 'Foreground marker' in private[0]
            assert 'UnsubmittedDraft' not in private[0]
            if mode == 'tui':
                assert 'VisibleStart' not in private[0]
                screen.clear()
                os.write(fd, b'Continued')
                wait(lambda: b'UnsubmittedDraftContinued' in screen)
            print('foreground finished; exactly one reply, ACK and decision', artifact)
    if mode == 'tui-persistent':
        wait(lambda: not scalar('select item from main_coordinator'))
        screen.clear()
        os.write(fd, b'CheckFence\r')
        wait(lambda: (home / 'fenced').exists())
        wait(lambda: b'VisibleEnd' in screen and scalar('select ready from main_coordinator'))
        assert scalar('select count(*) from tasks') == 5
        (home / '.fakeharness/third').touch()
        wait(lambda: effects() == (2, 2, 2))
        os.write(fd, b'/quit\r')
        wait(lambda: scalar('select state from main_coordinator') == 'idle')
        os.close(fd)
        os.waitpid(pid, 0)
        screen.clear()
        pid, fd = launch()
        wait(lambda: b'observer.ts' in screen)
        os.write(fd, b'AfterRestart\r')
        wait(lambda: 'AfterRestart' in (home / 'reviews').read_text())
        last = (home / 'reviews').read_text().splitlines()[-1]
        assert 'CheckFence' in last and 'ActiveRequest' in last and 'Private advisory' not in last
        assert effects() == (2, 2, 2)
    if mode not in ('tui', 'tui-idle', 'tui-persistent'):
        assert effects() == (0, 0, 0)
except Exception:
    print(screen[-900:], list(turn.glob('*')), db.execute('select state,kind,ready,item from main_coordinator').fetchall())
    if (turn.parent / 'tui/foreground.jsonl').exists():
        print((turn.parent / 'tui/foreground.jsonl').read_text()[-1100:])
    raise
finally:
    if pid:
        try:
            os.killpg(pid, signal.SIGKILL)
        except ProcessLookupError:
            pass
        os.close(fd)
        os.waitpid(pid, 0)
