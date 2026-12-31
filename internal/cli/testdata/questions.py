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

if mode=='compact':
    session=home/'.local/share/shephrd/main/manual/tui/foreground.jsonl'
    session.parent.mkdir(parents=True,exist_ok=True)
    entries=[dict(type='session',version=3,id='offline',cwd=str(home)),
             dict(type='message',id='11111111',parentId=None,message=dict(role='user',timestamp=1,content=[dict(type='text',text='old irrelevant'*8000),dict(type='image',mimeType='image/png',data='AA==')])),
             dict(type='message',id='22222222',parentId='11111111',message=dict(role='user',timestamp=2,content='Study latency')),
             dict(type='compaction',id='33333333',parentId='22222222',summary='Keep timezone labels',firstKeptEntryId='22222222',tokensBefore=40000)]
    session.write_text(''.join(json.dumps(dict(entry,timestamp='2026-01-01T00:00:00.000Z'))+'\n' for entry in entries))
screen=bytearray()
signal.alarm(120)
pid,fd=launch()
try:
    wait(lambda:b'observer.ts' in screen)
    def intercepts():
        log=home/'gate.log'
        return [json.loads(x)['body']['action'] for x in log.read_text().splitlines() if json.loads(x)['kind']=='intercept'] if log.exists() else []
    wait(lambda:scalar("select count(*) from events where name='plugins.changed'"))
    wait(lambda:scalar("select count(*) from plugin_cursors where plugin='macos-notify'"))
    if mode.startswith('result'):
        def delegate(i):
            opts=[] if i==2 else ['--verify-evidence']
            cli('task','create','--role','driver','--repo','api','--objective','Study latency','--acceptance','Verify samples',*opts)
            if mode=='results' and i in (5,7):
                path=home/'.fakeharness/script.json'
                script=json.loads(path.read_text())
                req=scalar(f"select seq from requests where task={i}")
                follow=['question','Publish the latency report or keep it local?'] if i==5 else ['result','Missing sample evidence']
                script[f't_{i}']=[[{'report':['result','Missing sample evidence']}, {'report':follow+['--request',str(req)]}, {'report':['note','Finished']}]]
                path.write_text(json.dumps(script))
            cli('task','start',f't_{i}')
        if mode.startswith('result-reuse'):
            viewer=str(home/'viewer')
            cli('inbox','viewer','issue','local',viewer)
            def items():
                return json.loads(subprocess.check_output([binary,'inbox','view'],env=dict(os.environ,SHEPHRD_VIEWER_FILE=viewer)))['items']
            cli('task','create','--role','driver','--repo','api','--objective','Study latency')
            for label in ('East','West'):
                cli('task','send','t_1','Verify '+label)
            requests=list(db.execute('select seq from requests order by seq'))
            assert len(requests)==3
            steps=[{'report':['result','Verified '+label,'--request',str(req)]} for label,(req,) in zip(('East','West'),requests[1:])]
            steps.extend([{'wait':'exit'},{'report':['note','Finished samples']}])
            (home/'.fakeharness/script.json').write_text(json.dumps({'t_1':[steps]}))
            cli('task','start','t_1')
            wait(lambda:count('result')==2)
            restart=mode=='result-reuse-restart'
            if restart:
                os.killpg(pid,signal.SIGKILL)
                os.close(fd)
                os.waitpid(pid,0)
                screen.clear()
                pid,fd=launch()
                wait(lambda:b'observer.ts' in screen)
            time.sleep(1)
            assert [x['review'] for x in items()]==['busy','busy'],items()
            assert not any(x.get('privateCall') for x in calls())
            fire('exit')
            wait(lambda:scalar("select count(*) from runs where liveness='exited'"))
            assert scalar('select state from tasks')=='running'
            assert list(db.execute('select state from requests order by seq'))==[('open',),('answered',),('answered',)]
            choice='owner' if restart else 'complete'
            wait(lambda:scalar(f"select count(*) from question_reviews where choice='{choice}'")==2)
            ready=items()
            assert [x['review'] for x in ready]==['main','main'],ready
            assert all(x['pending'] and x['unread'] and not x['read'] for x in ready)
            assert len(cli('main','decisions')['items'])==2
            assert sum(bool(x.get('privateCall')) for x in calls())==(0 if restart else 2)
            assert count('message')==2 and not count('escalated')
            sys.exit(0)
        if mode=='result-routing':
            for i in range(1,8): delegate(i)
            wait(lambda:scalar("select count(*) from question_reviews where choice!=''")==7)
            choices={x['task']:x['choice'] for x in cli('main','decisions')['items']}
            assert choices=={f't_{i}':'surface' if i<=3 else 'owner' for i in range(1,8)},choices
            assert list(db.execute("select task,json_extract(data,'$.question') from events where name='task.escalated' order by task"))==list(db.execute("select task,seq from events where task<=3 and name='task.question' order by task"))
            assert not intercepts() and not count('message') and not count('reply')
            assert scalar("select count(*) from grants")==0
            sys.exit(0)
        delegate(1)
        wait(intercepts)
        if mode!='results':
            if mode=='result-stop':
                foreground('Stop latency')
                (home/'resume').touch()
            if mode=='result-restart':
                os.killpg(pid,signal.SIGKILL)
                os.close(fd)
                os.waitpid(pid,0)
                screen.clear()
                pid,fd=launch()
                wait(lambda:b'observer.ts' in screen)
            wait(lambda:scalar("select count(*) from question_reviews where choice='owner'"))
            assert len(intercepts())==1 and not count('message')
            sys.exit(0)
        wait(lambda:count('result')==2)
        for i in range(2,10): delegate(i)
        wait(lambda:scalar("select count(*) from question_reviews where choice!=''")==13)
        assert [x['task'] for x in intercepts()]==['t_1','t_3']
        assert count('message')==2 and count('reply')==0 and count('escalated')==1
        assert all('t_999' not in x['body'] for x in intercepts())
        assert scalar("select count(*) from inbox_items where state!='pending'")==0
        items=cli('main','decisions')['items']
        assert sorted(x['choice'] for x in items)==sorted(['complete']*2+['evidence']*2+['owner']*6+['surface']+['superseded']*2),items
        question=scalar("select seq from events where task=5 and name='task.question'")
        assert question==scalar("select json_extract(data,'$.question') from events where name='task.escalated'")
        inbox=str(cli('inbox','--all'))
        assert 'awaiting_you' in inbox and 'Publish the latency report or keep it local?' in inbox
        sys.exit(0)
    wait(lambda:scalar("select count(*) from events where name='task.progress' and task!=1"))
    fire(0)
    if mode=='queued':
        wait(lambda:any(x.get('privateCall') for x in calls()))
        fire('third')
        wait(lambda:count('question')==2)
        cli('task','send','t_2','Stop processing these rows')
        wait(lambda:count('reply')+count('escalated')==2)
        assert count('escalated')==1 and not scalar("select count(*) from events where task=2 and name='task.reply'")
        sys.exit(0)
    if mode in ('input','stop','changed'):
        wait(intercepts)
        prompt={'input':'How about lunch?', 'stop':'Stop latency', 'changed':'Use a different statistic'}[mode]
        foreground(prompt)
        (home/'resume').touch()
        wait(lambda:count('escalated')+count('reply'))
        if mode=='input':
            assert count('reply')==1 and not count('escalated')
            wait(lambda:count('result')==1)
            assert intercepts()[0]['body']==scalar("select json_extract(data,'$.body') from events where name='task.reply'")
        else:
            assert not count('reply') and count('escalated')==1
        assert len(intercepts())==1
        assert prompt in [x for x in calls() if x.get('privateCall')][-1]['input']
        sys.exit(0)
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
    wait(lambda:(home/'notify.log').exists() and 'inbox.added' in (home/'notify.log').read_text())
    if mode=='compact':
        assert 'Keep timezone labels' in calls()[-1]['input'] and 'old irrelevant' not in calls()[-1]['input']
        sys.exit(0)
    assert 'Worker trace found missing rows' in calls()[-1]['input']
    assert json.loads(json.loads(calls()[-1]['input'])[-1]['content'])['children'][0]['state']=='running'
    assert calls()[-1]['thinking']=='low' and calls()[-1]['model']=='daily'
    wait(lambda:count('result')==1)
    cli('task','send','t_1','Compare windows')
    foreground('What about lunch?')
    fire(1)
    wait(lambda:len([x for x in calls() if x.get('privateCall')])==2)
    prior=len(intercepts())
    os.write(fd,b'How is latency going?\r')
    wait(lambda:any(x.get('held') for x in calls()))
    wait(lambda:any(x.get('overlapDone') for x in calls()))
    assert any(x.get('privateCall') and 'How is latency going?' in x['input'] for x in calls())
    assert len(intercepts())==prior and count('reply')==1
    (home/'finish').touch()
    wait(lambda:count('reply')==2)
    assert 'timestamps' in scalar("select data from events where name='task.reply' order by seq desc limit 1")
    wait(lambda:count('result')==2)
    private=lambda:[x for x in calls() if x.get('privateCall')]
    assert private()[-1]['model']=='other' and private()[-1]['thinking']=='high'
    assert 'How is latency going?' in private()[-1]['input']
    assert len(private())==3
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
        assert scalar('select reason from question_reviews order by event desc limit 1')==text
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
