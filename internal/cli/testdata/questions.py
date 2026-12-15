import fcntl, json, os, pathlib, pty, select, signal, sqlite3, struct, subprocess, sys, termios, time

binary, mode = sys.argv[1:]
home = pathlib.Path.home()
db = sqlite3.connect('file:' + str(home / '.local/state/shephrd/shephrd.db') + '?mode=ro', uri=True)

def scalar(sql):
    return db.execute(sql).fetchone()[0]

def launch():
    pid, fd = pty.fork()
    if not pid:
        os.execv(binary, [binary, 'main', 'interactive', '--manual'])
    fcntl.ioctl(fd, termios.TIOCSWINSZ, struct.pack('HHHH', 40, 120, 0, 0))
    return pid, fd

def cli(*args):
    return json.loads(subprocess.check_output([binary,*args]))

def calls():
    return [json.loads(x) for x in (home/'calls').read_text().splitlines()] if (home/'calls').exists() else []

def fire(i):
    (home/'.fakeharness'/str(i)).touch()

def count(kind):
    return scalar(f"select count(*) from events where name='task.{kind}'")

def wait(check):
    deadline = time.monotonic() + 25
    while not check():
        assert time.monotonic() < deadline
        if select.select([fd], [], [], .05)[0]:
            screen.extend(os.read(fd,65536))

def foreground(text):
    n=sum('settled' in x for x in calls())
    os.write(fd, text.encode()+b'\r')
    wait(lambda:sum('settled' in x for x in calls())>n)

screen=bytearray()
signal.alarm(120)
pid,fd=launch()
try:
    wait(lambda:b'observer.ts' in screen)
    def intercepts():
        log=home/'gate.log'
        return [json.loads(x)['body']['action'] for x in log.read_text().splitlines() if json.loads(x)['kind']=='intercept'] if log.exists() else []
    wait(lambda:scalar("select count(*) from events where name='plugins.changed'"))
    fire(0)
    if mode=='race':
        wait(intercepts)
        cli('task','data','set','t_1','--plugin','github','issue=43')
        (home/'resume').touch()
        wait(lambda:count('escalated'))
        assert len(intercepts())==1 and not count('reply')
        assert not scalar("select count(*) from events where name='plugin.blocked'")
        sys.exit(0)
    wait(lambda:count('reply')+count('escalated'))
    if mode=='veto':
        assert not count('reply') and scalar("select count(*) from events where name='plugin.blocked'")==1
        sys.exit(0)
    assert count('reply')==1 and 'Exclude gaps' in scalar("select data from events where name='task.reply'")
    assert intercepts()==[dict(caller='driver:main',task='t_1',reply_to=scalar("select seq from events where name='task.question'"),body=scalar("select json_extract(data,'$.body') from events where name='task.reply'"))]
    assert calls()[-1]['thinking']=='low' and calls()[-1]['model']=='daily'
    wait(lambda:count('result')==1)
    cli('task','send','t_1','Compare windows')
    foreground('What about lunch?')
    fire(1)
    wait(lambda:len([x for x in calls() if x.get('privateCall')])==2)
    foreground('How is latency going?')
    wait(lambda:count('reply')==2)
    assert 'timestamps' in scalar("select data from events where name='task.reply' order by seq desc limit 1")
    wait(lambda:count('result')==2)
    private=lambda:[x for x in calls() if x.get('privateCall')]
    assert private()[-1]['model']=='other' and private()[-1]['thinking']=='high'
    assert 'How is latency going?' in private()[-1]['input']
    cli('task','send','t_1','Explain remaining samples')
    before=len(private())
    for i in (2,3):
        fire(i)
        wait(lambda:count('escalated')==i-1)
    assert len(private())==before
    assert 'awaiting_you' in str(cli('inbox','--all'))
    fire(4)
    wait(lambda:count('escalated')==3)
    def start(i):
        n=len(private())
        fire(i)
        wait(lambda:len(private())>n)
    prior=len(intercepts())
    start(5)
    cli('task','data','set','t_1','--plugin','github','issue=42')
    wait(lambda:count('escalated')==4)
    assert len(intercepts())==prior
    start(6)
    question=str(scalar("select max(seq) from events where name='task.question'"))
    cli('task','send','t_1','Manual response','--reply-to',question)
    wait(lambda:scalar("select count(*) from question_reviews where choice='superseded'")==1)
    assert [x['body'] for x in intercepts()[prior:]]==['Manual response']
    for i,text in enumerate(['No estimates anywhere','Change the goal to costs','Stop latency'],7):
        start(i)
        foreground(text)
        wait(lambda:count('escalated')==i-2)
        assert text in private()[-1]['input']
    start(10)
    n=len(private())
    os.killpg(pid,signal.SIGKILL)
    os.close(fd)
    os.waitpid(pid,0)
    screen.clear()
    pid,fd=launch()
    wait(lambda:b'observer.ts' in screen)
    wait(lambda:count('escalated')==8)
    assert len(private())==n and count('reply')==3
    session=home/'.local/share/shephrd/main/manual/tui/foreground.jsonl'
    messages=[json.loads(line)['message'] for line in session.read_text().splitlines() if json.loads(line)['type']=='message']
    assert [m['role'] for m in messages]==['system']+['user','assistant']*5
    assert 'Exclude gaps' not in session.read_text()
except BaseException as error:
    if not isinstance(error,SystemExit):
        print(calls(),list(db.execute('select * from question_reviews')),list(db.execute('select seq,name from events')))
    raise
finally:
    try: os.killpg(pid,signal.SIGKILL)
    except ProcessLookupError: pass
    os.close(fd)
    os.waitpid(pid,0)
