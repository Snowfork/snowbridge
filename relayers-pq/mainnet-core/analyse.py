"""Builds the PQ Orbit core from a real mainnet beacon state (Phase0..Fulu SSZ layout) and works out
signatures per slot and the odds of an attacker passing each vote rule.
Usage: analyse.py <state.ssz>"""
import hashlib, math, random, struct, sys
from collections import Counter, defaultdict
CORE, ORBIT, SPE, SIG, FAR = 7168, 1024, 32, 2264, 2**64 - 1
s = open(sys.argv[1], "rb").read(); u4 = lambda o: struct.unpack_from("<I", s, o)[0]; u8 = lambda o: struct.unpack_from("<Q", s, o)[0]
slot, gvr = u8(40), s[8:40].hex()
o = 8 + 32 + 8 + 16 + 112 + 2 * 8192 * 32 + 4 + 72 + 4 + 8      # offset of the `validators` offset
start, end = u4(o), u4(o + 4); assert (end - start) % 121 == 0
epoch = slot // SPE; n = (end - start) // 121
print(f"slot {slot} epoch {epoch}, genesis_validators_root {gvr[:16]}, {n} validators in registry")
act = []
for i in range(n):
    b = start + 121 * i
    eb, slashed, elig, a, x, w = struct.unpack_from("<QBQQQQ", s, b + 80)
    if a <= epoch < x: act.append((eb, slashed, x, i, s[b + 48:b + 80]))
tot = sum(v[0] for v in act); print(f"active {len(act)}, stake {tot/1e15:.2f}M ETH")
tie = lambda i: hashlib.sha256(b"analysis" + i.to_bytes(8, "little")).digest()[:8]   # ties rotate by a hash, as in the spec
pool = [v for v in act if not v[1] and v[2] == FAR]
core = sorted(pool, key=lambda v: (-v[0], tie(v[3])))[:CORE]
bal = [v[0] / 1e9 for v in core]; ct = sum(bal)
print(f"core {len(core)}: {ct/1e6:.2f}M ETH = {100*ct*1e9/tot:.1f}% of active stake; balance max {bal[0]:.0f} median {bal[CORE//2]:.0f} min {bal[-1]:.0f}, mean {ct/CORE:.0f}")
print("core balances:", dict(sorted(Counter("2048" if b >= 2048 else "1024-2047" if b >= 1024 else "256-1023" if b >= 256 else "33-255" if b > 32 else "32" for b in bal).items())))
print(f"validators tied at the core's lowest balance: {sum(v[0]/1e9 == bal[-1] for v in pool)}, of which in core {sum(b == bal[-1] for b in bal)}")
own = defaultdict(float)
for v, b in zip(core, bal): own[v[4][12:] if v[4][0] in (1, 2) else v[4]] += b
top = sorted(own.values(), reverse=True); print(f"withdrawal addresses in core {len(own)}; largest hold", [f"{100*t/ct:.1f}%" for t in top[:5]], f"top 10 {100*sum(top[:10])/ct:.0f}%, top 20 {100*sum(top[:20])/ct:.0f}%")
rng = random.Random(1); need = {2/3: [], 1/3: []}; size = []; items = list(range(CORE + ORBIT))
for _ in range(60):                                             # 60 epochs of 32 slots
    rng.shuffle(items)
    for k in range(SPE):
        d = sorted((bal[i] for i in items[k * 256:(k + 1) * 256] if i < CORE), reverse=True); size.append(len(d)); w = sum(d)
        for t, l in need.items():
            c = 0; j = 0
            while c < w * t: c += d[j]; j += 1
            l.append(j)
print(f"core members on duty per slot: {min(size)}-{max(size)}, mean {sum(size)/len(size):.0f}")
for t, l in need.items(): l.sort(); print(f"signatures for {t:.2f} of slot, heaviest first, all voting: mean {sum(l)/len(l):.0f}, max {l[-1]} = {l[-1]*SIG/1024:.0f} KiB")
def bound(prob, t, m=224):
    """Chernoff bound, log2. prob(b) = chance a member is the attacker's. Holds for draws without replacement (Hoeffding)."""
    c = Counter(); mx = max(bal)
    for i, b in enumerate(bal): c[(b / mx, prob(i))] += 1
    f = lambda lam: math.log(sum(k * (p * math.exp(lam * b * (1 - t)) + (1 - p) * math.exp(-lam * b * t)) for (b, p), k in c.items()) / CORE)
    lo, hi = 0.0, 60.0
    for _ in range(80):
        a, z = lo + (hi - lo) / 3, hi - (hi - lo) / 3
        if f(a) < f(z): hi = z
        else: lo = a
    return min(0, m * f((lo + hi) / 2) / math.log(2))
def largest(p):
    c, k = 0, 0
    while c < p * ct: c += bal[k]; k += 1
    return lambda i: 1.0 if i < k else 0.0
def smallest(p):
    c, k = 0, CORE
    while c < p * ct: k -= 1; c += bal[k]
    return lambda i: 1.0 if i >= k else 0.0
print("upper bound on attacker passing one slot (log2): attacker spread evenly / holding the largest / holding the smallest")
for t in (2/3, 1/3):
    for p in (.2, .25, .3, 1/3): print(f"  rule {t:.2f} attacker {p:.2f}: " + " / ".join(f"{bound(q, t):.0f}" for q in (lambda i: p, largest(p), smallest(p))))
