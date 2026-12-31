"""Compares the proof tool's JSON output with the clients' own JSON of the same states.
Usage: crosscheck.py <capture dir> <out dir> <snapshot epoch>. Assumes 8 slots per epoch (minimal preset)."""
import json,sys
cap,out,e0=sys.argv[1],sys.argv[2],int(sys.argv[3]); L=lambda p:json.load(open(p))
sn=L(out+'/snapshot.json'); st=L(f"{cap}/states/{sn['header']['slot']}.json")['data']
def chk(sp,st,e,held):
    a=next(x for x in st['attesting_sets'] if int(x['epoch'])==e); s=sp['attesting_set']
    assert list(map(int,a['core']))==s['core'] and list(map(int,a['orbit']))==s['orbit']
    held=dict(held); held.update({m['index']:m for m in sp['members']}); held={i:held[i] for i in s['core']}
    for i,m in held.items():
        v=st['validators'][i]; assert v['pubkey']==m['pubkey'] and int(v['effective_balance'])==m['effective_balance']
    return held
import glob
h=chk(sn['set'],st,e0,{}); n=0
for f in sorted(glob.glob(out+'/update-*.json')):
    u=L(f); hd=u['confirmation']['attested_header']; st=L(f"{cap}/states/{hd['slot']}.json")['data']; e=hd['slot']//8
    h=chk(u['next_core'],st,e+1,h); n+=1
    if u['finality']: 
        r=L(f"{cap}/blocks/{u['finality']['finalized_header']['slot']}.header.json")['data']['root']; assert r==st['finalized_checkpoint']['root']
print(out.split('/')[-1],'snapshot and',n,'updates agree with client JSON')
