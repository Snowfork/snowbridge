//! SSZ hashing and Merkle proofs, including the progressive (EIP-7916) trees of the PQ beacon state.
use crate::H;
use alloc::vec::Vec;

#[cfg(not(feature = "host-hash"))]
pub fn sha256(data: &[u8]) -> [u8; 32] { use sha2::Digest; sha2::Sha256::digest(data).into() }
#[cfg(feature = "host-hash")]
unsafe extern "Rust" {
    #[link_name = "pq_light_client_sha256"]
    pub safe fn sha256(data: &[u8]) -> [u8; 32];
}
pub fn hash(a: &H, b: &H) -> H {
    let mut both = [0; 64]; both[..32].copy_from_slice(&a.0); both[32..].copy_from_slice(&b.0);
    crate::B(sha256(&both))
}
pub fn chunk(bytes: &[u8]) -> H { let mut c = [0; 32]; c[..bytes.len()].copy_from_slice(bytes); crate::B(c) }
pub fn uint(n: u64) -> H { chunk(&n.to_le_bytes()) }

/// Root of `nodes` in a tree of `2^depth` leaves, padded with zero chunks.
pub fn merkleize(mut nodes: Vec<H>, depth: u32) -> H {
    let mut zero = H::default();
    for _ in 0..depth {
        if nodes.len() % 2 == 1 { nodes.push(zero) }
        for i in 0..nodes.len() / 2 { nodes[i] = hash(&nodes[2 * i], &nodes[2 * i + 1]) }
        nodes.truncate(nodes.len() / 2);
        zero = hash(&zero, &zero);
    }
    nodes.first().copied().unwrap_or(zero)
}
/// Root of a progressive tree: subtrees of 1, 4, 16, ... leaves on the left, the rest on the right.
pub fn progressive(chunks: &[H]) -> H {
    let mut parts = Vec::new();
    let (mut rest, mut depth) = (chunks, 0);
    while !rest.is_empty() {
        let (now, later) = rest.split_at(rest.len().min(1 << depth));
        parts.push(merkleize(now.to_vec(), depth));
        (rest, depth) = (later, depth + 2);
    }
    parts.iter().rev().fold(H::default(), |right, left| hash(left, &right))
}
/// Generalized index of leaf `i` in the progressive tree rooted at `base`.
pub fn progressive_gindex(base: u64, mut i: u64) -> u64 {
    let (mut g, mut size) = (base, 1);
    while i >= size { i -= size; g = 2 * g + 1; size *= 4; }
    2 * g * size + i
}

/// Root that a bottom-up `branch` gives `leaf` at `gindex`. None if the branch has the wrong length.
pub fn branch_root(leaf: H, branch: &[H], gindex: u64) -> Option<H> {
    if branch.len() as u32 != gindex.ilog2() { return None }
    Some(branch.iter().enumerate().fold(leaf, |x, (i, n)| if gindex >> i & 1 == 1 { hash(n, &x) } else { hash(&x, n) }))
}

/// Whether `leaf` lies under `node`, and if so whether it is in its left half.
pub fn is_left(leaf: u64, node: u64) -> Option<bool> {
    let below = leaf.checked_ilog2()?.checked_sub(node.ilog2() + 1)?;
    (leaf >> (below + 1) == node).then_some(leaf >> below & 1 == 0)
}
/// Root proven by many leaves at once. `leaves` are (generalized index, node) from left to right in the tree, and
/// `proof` holds the missing nodes in the same order. Any leaf out of place, or a proof node left over, gives None.
pub fn multiproof_root(leaves: &[(u64, H)], proof: &[H]) -> Option<H> {
    fn walk(g: u64, leaves: &[(u64, H)], proof: &mut core::slice::Iter<H>) -> Option<H> {
        match leaves {
            [] => return proof.next().copied(),
            [(at, node)] if *at == g => return Some(*node),
            _ => {}
        }
        let mut left = 0;
        while left < leaves.len() && is_left(leaves[left].0, g)? { left += 1 }
        let (a, b) = leaves.split_at(left);
        let a = walk(2 * g, a, proof)?;
        Some(hash(&a, &walk(2 * g + 1, b, proof)?))
    }
    let mut proof = proof.iter();
    let root = walk(1, leaves, &mut proof)?;
    proof.next().is_none().then_some(root)
}
