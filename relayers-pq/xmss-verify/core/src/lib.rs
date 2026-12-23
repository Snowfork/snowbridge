//! Checks a batch of leanXMSS votes. no_std, so the same code can run in a runtime.
//! All leanVM-version-specific encoding lives here: 0.24 keys are `root || P`, leaf index little-endian.
#![no_std]
use lean_xmss::{LeanXmssPublicKey, LeanXmssSignature, verify};
pub const PK: usize = 40;
pub const MSG: usize = 32;
pub const SIG: usize = 2264;
pub const RECORD: usize = PK + MSG + SIG;

/// Whether `sig` is `pk`'s signature of a 32-byte signing root (zero-padded to 40 bytes, as Lighthouse does).
pub fn verify_vote(pk: &[u8; PK], root: &[u8; MSG], sig: &[u8; SIG]) -> bool {
    let mut m = [0u8; 40];
    m[..MSG].copy_from_slice(root);
    verify(&LeanXmssPublicKey::from_bytes(pk), &m, &LeanXmssSignature::from_bytes(sig))
}
/// Number of valid records in `data`: key, signing root and signature, back to back.
pub fn count_valid(data: &[u8]) -> u32 {
    data.chunks_exact(RECORD).filter(|r| {
        let (pk, rest) = r.split_at(PK);
        let (root, sig) = rest.split_at(MSG);
        verify_vote(pk.try_into().unwrap(), root.try_into().unwrap(), sig.try_into().unwrap())
    }).count() as u32
}

use sha2::{Digest, Sha256};
fn h2(a: &[u8], b: &[u8]) -> [u8; 32] { Sha256::new().chain_update(a).chain_update(b).finalize().into() }

/// Spec-style whole-list committee shuffle (`compute_shuffled_index` for every position), in place:
/// afterwards `list[i]` is the member at shuffled position `i`. Mainnet uses 90 rounds, the minimal preset 10.
pub fn shuffle(list: &mut [u32], seed: &[u8; 32], rounds: u8) {
    let n = list.len();
    if n < 2 { return }
    for r in (0..rounds).rev() {
        let mut b = [0u8; 37]; b[..32].copy_from_slice(seed); b[32] = r;
        let pivot = (u64::from_le_bytes(Sha256::digest(&b[..33])[..8].try_into().unwrap()) % n as u64) as usize;
        let (mut cur, mut src) = (usize::MAX, [0u8; 32]);
        // Each pair {i, flip} is decided by one bit at its larger index.
        for (lo, hi) in [(0, pivot + 1), (pivot + 1, n)] {
            let sum = lo + hi - 1;
            for p in (lo + hi).div_ceil(2)..hi {
                if p / 256 != cur { cur = p / 256; b[33..].copy_from_slice(&(cur as u32).to_le_bytes()); src = Sha256::digest(b).into(); }
                if src[p % 256 / 8] >> (p % 8) & 1 == 1 { list.swap(p, sum - p); }
            }
        }
    }
}

/// Bytes per core table entry: index (8), key (40), effective balance (8).
pub const MEMBER: usize = 56;
/// Merkle root over the core table: `CoreMember` containers in a binary tree. Same hash count, to within a
/// few dozen, as EIP-8566's `core_root`; not its exact list layout. `nodes` needs one slot per member.
pub fn table_root(table: &[u8], nodes: &mut [[u8; 32]]) -> [u8; 32] {
    let z = [0u8; 32];
    let mut n = table.len() / MEMBER;
    for (m, out) in table.chunks_exact(MEMBER).zip(nodes.iter_mut()) {
        let key = h2(&m[8..48], &z[..24]);
        *out = h2(&h2(&[&m[..8], &z[..24]].concat_pad(), &key), &h2(&[&m[48..], &z[..24]].concat_pad(), &z));
    }
    while n > 1 {
        for i in 0..n.div_ceil(2) { nodes[i] = h2(&nodes[2 * i], if 2 * i + 1 < n { &nodes[2 * i + 1] } else { &z }); }
        n = n.div_ceil(2);
    }
    nodes[0]
}
trait ConcatPad { fn concat_pad(&self) -> [u8; 32]; }
impl ConcatPad for [&[u8]; 2] { fn concat_pad(&self) -> [u8; 32] { let mut o = [0; 32]; o[..8].copy_from_slice(self[0]); o } }
/// `n` two-to-one SHA-256 hashes, to cost Merkle proofs.
pub fn hash_chain(n: u32) -> [u8; 32] { let mut x = [7u8; 32]; for _ in 0..n { x = h2(&x, &x); } x }
