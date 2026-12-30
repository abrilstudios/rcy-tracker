"""Integration check against Atlantis's own CLI. Only uses generated test pulses."""
import json, pathlib, struct, subprocess, sys, tempfile, time, wave
from array import array
P = pathlib.Path
engine = P(sys.argv[1]).resolve()
adapter = P('rcy-render').resolve()

def samples(p):
    a = array('f')
    a.frombytes(p.read_bytes()[44:])
    if sys.byteorder != 'little':
        a.byteswap()
    return a

with tempfile.TemporaryDirectory() as d:
    root = P(d)
    bank = root / 'test bank'
    bank.mkdir()
    sr = 48000
    frames = round(8*4*60*sr/164.484)
    programs = []
    events = []
    for c in (1,2,3):
        with wave.open(str(bank/f'{c}.wav'),'wb') as w:
            w.setparams((1,2,sr,0,'NONE',''))
            w.writeframes(struct.pack('<h',3000*c)*32 + bytes(6000))
        program = dict(model='s1000',samples=[dict(id='pulse',uri=f'{c}.wav')],
                       program=dict(keygroups=[dict(zones=[dict(sample_id='pulse')])]))
        path = bank/f'{c}.json'
        path.write_text(json.dumps(program))
        programs.append(dict(channel=c,path=str(path.relative_to(root))))
    for i in range(73):
        c = i%3+1
        pos = [4095,4096,4097][i] if i<3 else 4100+i*7000
        events.extend([dict(channel=c,sample=pos,type='note_on',note=60,velocity=115),
                       dict(channel=c,sample=pos+1104,type='note_off',note=60)])
    events.sort(key=lambda x:x['sample'])
    plan = dict(sample_rate=sr, frames=frames, programs=programs, events=events)
    def run(name, data=plan, ok=True):
        file = root/'plan.json'
        file.write_text(json.dumps(data))
        r = subprocess.run([adapter,file,root/name,'--stems'],capture_output=True,text=True)
        assert (r.returncode==0)==ok, r.stderr
        return r
    start = time.perf_counter()
    print(run('a').stdout.strip())
    elapsed = time.perf_counter()-start
    print('%.3fs wall time for %.3fs audio, %.1fx realtime'%(elapsed, frames/sr, frames/sr/elapsed))
    run('b')
    stems=[]
    for c in (1,2,3):
        stem = root/'a'/f'ch{c}.wav'
        trace = stem.with_suffix('.json')
        expected = [{k:v for k,v in e.items() if k!='channel'} for e in events if e['channel']==c]
        assert json.loads(trace.read_text())==expected
        ref = root/'ref.wav'
        subprocess.run([engine,'--program',bank/f'{c}.json','--midi',trace,'--sr',str(sr),
                        '--frames',str(frames),'--out',ref],check=True)
        assert ref.read_bytes()==stem.read_bytes()
        a = samples(stem)
        first = next(i//2 for i,x in enumerate(a) if abs(x)>1e-5)
        print('channel', c, 'first signal',first)
        assert first==expected[0]['sample']
        stems.append(a)
    mix = root/'a'/'mix.wav'
    assert mix.read_bytes()==(root/'b'/'mix.wav').read_bytes()
    assert len(samples(mix))==2*frames
    assert all(abs(x-(a+b+c))<1e-6 for x,a,b,c in zip(samples(mix),*stems))
    ctrl = [dict(channel=1,sample=8,type=t,value=v) for t,v in
            [('pitch_bend',8192),('modwheel',1),('aftertouch',3)]]
    ctrl += [dict(channel=1,sample=8,type='all_notes_off')]
    run('control',dict(plan,events=ctrl))
    assert [x['type'] for x in json.loads((root/'control/ch1.json').read_text())]==[e['type'] for e in ctrl]
    for bad in [[dict(events[0],channel=4)],events[::-1],[events[0]]*201,
                [dict(events[0],sample=frames)],[dict(events[0],type='bad')]]:
        run('bad',dict(plan,events=bad),False)
        assert not (root/'bad').exists()
    run('a',ok=False)
    assert mix.read_bytes()==(root/'b'/'mix.wav').read_bytes()
    print('PASS')
    if len(sys.argv)>2:
        tracker=P(sys.argv[2]).resolve()
        fixture=root/'fixture.json'
        args=[tracker,'render',fixture,'--renderer',adapter,'--stems']
        for p in programs:
            args.extend(['--program',str(p['channel'])+'='+str(root/p['path'])])
        for scale in (1,6):
            tracks=[]
            for c in range(3):
                row='.'*(c*scale)+'x'+'.'*((16-c)*scale-1)
                tracks.append(dict(channel=c,base_note=60,pieces={'x':0},bars=[row],
                                   gate=scale*0.5, bend_at={'1:1':0}))
            fixture.write_text(json.dumps(dict(bpm=164.484,steps_per_bar=16*scale,tracks=tracks)))
            out=root/f'grid{scale}.wav'
            subprocess.run(args+['--out',out],check=True)
            assert max(samples(out))>0
            for c in range(1,4):
                assert max(samples(root/f'grid{scale}.ch{c}.wav'))>0
        for suffix in ['.wav','.plan.json']:
            assert (root/('grid1'+suffix)).read_bytes()==(root/('grid6'+suffix)).read_bytes()
        print('Tracker integration PASS')
