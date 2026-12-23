"""Checks that a capture supports both vote rules (two-thirds and one-third of one slot), using only the saved files.
Signatures are not verified here. Usage: check_vectors.py <capture dir>"""
import glob, hashlib, json, os, sys
d = sys.argv[1]; load = lambda p: json.load(open(os.path.join(d, p)))["data"]
spec = load("spec.json"); spe = int(spec["SLOTS_PER_EPOCH"])
slots = sorted(int(os.path.basename(p)[:-4]) for p in glob.glob(d + "/blocks/*.ssz"))
blocks = {s: load(f"blocks/{s}.json")["message"] for s in slots}
roots = {load(f"blocks/{s}.header.json")["root"]: s for s in slots}
states = {s: load(f"states/{s}.json") for s in slots}
H = lambda b: hashlib.sha256(b).digest()
def bits(h):
    b = bytes.fromhex(h[2:]); return [(b[i // 8] >> (i % 8)) & 1 for i in range(len(b) * 8)]
def shuffled(i, n, seed):
    for r in range(int(spec["SHUFFLE_ROUND_COUNT"])):
        piv = int.from_bytes(H(seed + bytes([r]))[:8], "little") % n
        f = (piv + n - i) % n; p = max(i, f)
        src = H(seed + bytes([r]) + (p // 256).to_bytes(4, "little"))
        if (src[(p % 256) // 8] >> (p % 8)) & 1: i = f
    return i
def aset(st, e): return next(a for a in st["attesting_sets"] if int(a["epoch"]) == e)
def duty(st, e):
    """Committees recomputed from the attesting set and RANDAO mix, as the pallet must."""
    a = aset(st, e); idx = sorted(map(int, a["core"] + a["orbit"])); n = len(idx)
    N = int(spec["EPOCHS_PER_HISTORICAL_VECTOR"])
    mix = bytes.fromhex(st["randao_mixes"][(e + N - int(spec["MIN_SEED_LOOKAHEAD"]) - 1) % N][2:])
    seed = H(bytes.fromhex(spec["DOMAIN_BEACON_ATTESTER"][2:]) + e.to_bytes(8, "little") + mix)
    per = max(1, min(int(spec["MAX_COMMITTEES_PER_SLOT"]), n // spe // int(spec["TARGET_COMMITTEE_SIZE"]))); cnt = per * spe
    return {(e * spe + s, c): [idx[shuffled(i, n, seed)] for i in range(n * (s * per + c) // cnt, n * (s * per + c + 1) // cnt)] for s in range(spe) for c in range(per)}
ok = True; D = {}
for p in sorted(glob.glob(d + "/duties/*.json")):
    e = int(os.path.basename(p)[:-5]); want = {(int(c["slot"]), int(c["index"])): list(map(int, c["validators"])) for c in load(f"duties/{e}.json")}
    # prefer a state from the epoch before: that is what a set update uses
    src = [s for s in slots if s // spe == e - 1] or [s for s in slots if s // spe == e]
    D[e] = duty(states[src[-1]], e); same = D[e] == want; ok &= same
    a = aset(states[src[-1]], e); print(f"epoch {e}: core {len(a['core'])} orbit {len(a['orbit'])}, shuffle from slot {src[-1]} state matches client: {same}")
votes, target = {}, {}
for s in slots:
    for a in blocks[s]["body"]["attestations"]:
        x = a["data"]; vs = int(x["slot"]); e = vs // spe
        if e not in D: continue
        mem = [v for c, b in enumerate(bits(a["committee_bits"])) if b for v in D[e][(vs, c)]]
        who = {v for v, b in zip(mem, bits(a["aggregation_bits"])) if b}; assert len(who) == len(a["signature"])
        votes.setdefault((vs, x["beacon_block_root"]), set()).update(who); target.setdefault((int(x["target"]["epoch"]), x["target"]["root"]), set()).update(who)
bal = [int(v["effective_balance"]) for v in states[slots[-1]]["validators"]]; W = lambda x: sum(bal[v] for v in x)
good = 0
for (vs, r), who in sorted(votes.items()):
    e = vs // spe; core = set(map(int, aset(states[slots[-1]] if e >= slots[-1] // spe - 1 else states[[s for s in slots if s // spe == e][-1]], e)["core"]))
    on = {v for (s, c), m in D[e].items() if s == vs for v in m} & core
    if r in roots and 3 * W(who & core) >= 2 * W(on): good += 1
print(f"one-slot rule: {good} of {len({v for v, _ in votes})} slots pass")
for (e, r), who in sorted(target.items()):
    core = set(map(int, aset(states[[s for s in slots if s // spe == e][-1]], e)["core"])); print(f"whole-core rule: epoch {e} target {r[:12]} {100 * W(who & core) // W(core)}% of core stake")
print("finalised epoch per state:", sorted({int(s["finalized_checkpoint"]["epoch"]) for s in states.values()}))
sets = {int(a["epoch"]): set(a["core"]) for s in states.values() for a in s["attesting_sets"]}
print("core changes:", {e: len(sets[e] ^ sets[e - 1]) for e in sorted(sets) if e - 1 in sets})
sys.exit(not (ok and good))
