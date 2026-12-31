"""Size and hash count of one multiproof for the core's registry records in a real mainnet state: what an update costs
without `core_root`. Usage: registry_proof.py <state.ssz>"""
import hashlib, struct, sys
s = open(sys.argv[1], "rb").read(); u4 = lambda o: struct.unpack_from("<I", s, o)[0]
o = 8 + 32 + 8 + 16 + 112 + 2 * 8192 * 32 + 4 + 72 + 4 + 8; a, e = u4(o), u4(o + 4); ep = struct.unpack_from("<Q", s, 40)[0] // 32; n = (e - a) // 121
v = []
for i in range(n):
    eb, sl, _, ac, ex, _ = struct.unpack_from("<QBQQQQ", s, a + 121 * i + 80)
    if ac <= ep < ex and not sl and ex == 2**64 - 1: v.append((-eb, hashlib.sha256(b"analysis" + i.to_bytes(8, "little")).digest()[:8], i))
cur = {x[2] for x in sorted(v)[:7168]}; sib = hashes = 0; width = n
while width > 1:
    sib += sum(1 for i in cur if i ^ 1 not in cur and i ^ 1 < width); cur = {i >> 1 for i in cur}; hashes += len(cur); width = (width + 1) // 2
# Per record: 8-field container (7 hashes) plus the 2-chunk key (1); proof carries index, key, balance and
# 3 sibling hashes for the other fields (credentials; slashed..exit epochs; withdrawable epoch).
rec = 7168 * (8 + 40 + 8 + 3 * 32); hashes += 7168 * 5
print(f"registry siblings {sib} = {sib*32/2**20:.2f} MiB, records {rec/2**20:.2f} MiB, total {(sib*32+rec)/2**20:.2f} MiB, about {hashes} hashes")
