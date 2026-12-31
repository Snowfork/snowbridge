"""For recent slots, test the one-slot rule on a running devnet: which core members were on
duty, what share of their stake voted for one block, and whether that reaches two-thirds.
Usage: check_slots.py <beacon-api host:port> [slots]"""
import json, sys, urllib.request
api = "http://" + sys.argv[1]; count = int(sys.argv[2]) if len(sys.argv) > 2 else 24
def get(p):
    try: return json.load(urllib.request.urlopen(api + p, timeout=20))["data"]
    except urllib.error.HTTPError: return None
def bits(h):
    b = bytes.fromhex(h[2:]); return [(b[i // 8] >> (i % 8)) & 1 for i in range(len(b) * 8)]
head = int(get("/eth/v1/beacon/headers/head")["header"]["message"]["slot"])
spe = int(get("/eth/v1/config/spec")["SLOTS_PER_EPOCH"])
state = get("/eth/v2/debug/beacon/states/head")
bal = [int(v["effective_balance"]) for v in state["validators"]]
sets = {int(a["epoch"]): a for a in state["attesting_sets"]}
print("sets", {e: (len(a["core"]), len(a["orbit"])) for e, a in sets.items()}, "head", head)
votes, sizes = {}, set()
for s in range(max(1, head - count), head + 1):
    b = get(f"/eth/v2/beacon/blocks/{s}")
    if not b: continue
    for a in b["message"]["body"]["attestations"]:
        d = a["data"]; vs = int(d["slot"]); e = vs // spe
        if e not in sets: continue
        sizes |= {(len(x) - 2) // 2 for x in a["signature"]}
        com = {int(c["index"]): [int(i) for i in c["validators"]] for c in get(f"/eth/v1/beacon/states/head/committees?epoch={e}&slot={vs}")}
        cb = [i for i, x in enumerate(bits(a["committee_bits"])) if x]
        members = [v for i in cb for v in com[i]]; ab = bits(a["aggregation_bits"])
        who = {v for v, x in zip(members, ab) if x}
        assert len(who) == len(a["signature"]), "bits and signatures differ"
        votes.setdefault(vs, {}).setdefault(d["beacon_block_root"], set()).update(who)
        votes[vs]["duty"] = {v for c in com.values() for v in c}
for vs, r in sorted(votes.items()):
    core = set(map(int, sets[vs // spe]["core"])); duty = r.pop("duty") & core; w = sum(bal[v] for v in duty)
    root, who = max(r.items(), key=lambda x: sum(bal[v] for v in x[1] & core)); got = sum(bal[v] for v in who & core)
    print(f"slot {vs}: on duty {len(duty)}, voted {len(who & core)}, stake {100*got/w:.0f}% {'PASS' if 3*got >= 2*w else 'below 2/3'}")
print("signature bytes", sizes)
