//! A small SSZ schema: splits raw SSZ into fields, builds the hash tree, and makes proofs from it.
//! A wrong schema shows up as a state root that doesn't match the block's.
use pq_light_client::{H, merkle::*};
use rayon::prelude::*;

pub enum T {
    /// `n` bytes: integers, bools, roots, keys, bit vectors.
    Fixed(usize),
    Vector(Box<T>, usize),
    /// Element and maximum length.
    List(Box<T>, usize),
    Progressive(Box<T>),
    ProgressiveBitlist,
    Container(Vec<(&'static str, T)>),
    /// Fields with their positions in the progressive tree.
    ProgressiveContainer(Vec<(&'static str, T, u64)>),
}
use T::*;
pub struct Node { pub root: H, kids: Option<Box<(Node, Node)>> }
fn leaf(root: H) -> Node { Node { root, kids: None } }
fn pair(a: Node, b: Node) -> Node { Node { root: hash(&a.root, &b.root), kids: Some(Box::new((a, b))) } }

impl T {
    /// Size in bytes, or None if it varies.
    pub fn size(&self) -> Option<usize> {
        match self {
            Fixed(n) => Some(*n),
            Vector(t, n) => t.size().map(|s| s * n),
            Container(f) => f.iter().map(|x| x.1.size()).sum(),
            _ => None,
        }
    }
    /// Smallest valid encoding: zeros and empty lists.
    pub fn empty(&self) -> Vec<u8> {
        match (self, self.size()) {
            (_, Some(n)) => vec![0; n],
            (Vector(t, n), _) => join(&vec![(t.empty(), t.size().is_none()); *n]),
            (Container(f), _) => join(&f.iter().map(|x| (x.1.empty(), x.1.size().is_none())).collect::<Vec<_>>()),
            (ProgressiveContainer(f), _) => join(&f.iter().map(|x| (x.1.empty(), x.1.size().is_none())).collect::<Vec<_>>()),
            _ => vec![],
        }
    }
    fn kinds(&self) -> Vec<&T> {
        match self { Container(f) => f.iter().map(|x| &x.1).collect(), ProgressiveContainer(f) => f.iter().map(|x| &x.1).collect(), _ => panic!("not a container") }
    }
    /// The encoding of each field of a container.
    pub fn fields<'a>(&self, data: &'a [u8]) -> Vec<&'a [u8]> {
        let kinds = self.kinds();
        let (mut at, mut spans) = (0, vec![]);
        for k in &kinds {
            let len = k.size().unwrap_or(4);
            spans.push(if k.size().is_some() { (at, at + len) } else { (offset(data, at), usize::MAX) });
            at += len;
        }
        let mut end = data.len();
        for (s, k) in spans.iter_mut().zip(&kinds).rev() { if k.size().is_none() { s.1 = end; end = s.0; } }
        spans.into_iter().map(|(a, b)| &data[a..b]).collect()
    }
    pub fn field<'a>(&self, data: &'a [u8], name: &str) -> &'a [u8] {
        let names: Vec<_> = match self { Container(f) => f.iter().map(|x| x.0).collect(), ProgressiveContainer(f) => f.iter().map(|x| x.0).collect(), _ => vec![] };
        self.fields(data)[names.iter().position(|n| *n == name).unwrap_or_else(|| panic!("no field {name}"))]
    }
    fn elements<'a>(&self, data: &'a [u8]) -> Vec<&'a [u8]> {
        match self.size() {
            Some(n) => { assert_eq!(data.len() % n, 0, "partial element"); data.chunks(n).collect() }
            None if data.is_empty() => vec![],
            None => {
                let mut at: Vec<_> = (0..offset(data, 0) / 4).map(|i| offset(data, 4 * i)).collect();
                at.push(data.len());
                at.windows(2).map(|w| &data[w[0]..w[1]]).collect()
            }
        }
    }
    pub fn tree(&self, data: &[u8]) -> Node {
        match self {
            Fixed(n) => { assert_eq!(data.len(), *n); let c = chunks(data); let d = depth(c.len()); full(c, d) }
            Vector(t, n) => { let c = t.leaves(data); let d = depth(t.per_chunk(*n)); full(c, d) }
            List(t, max) => { let n = t.elements(data).len(); assert!(n <= *max); pair(full(t.leaves(data), depth(t.per_chunk(*max))), leaf(uint(n as u64))) }
            ProgressiveBitlist => {
                // The highest set bit marks the length and isn't part of the list.
                let last = *data.last().expect("bit list without end marker"); let len = data.len() * 8 - 1 - last.leading_zeros() as usize;
                let mut bits = data.to_vec(); bits[len / 8] &= !(1 << (len % 8)); bits.truncate(len.div_ceil(8));
                pair(progressive(chunks(&bits), 0), leaf(uint(len as u64)))
            }
            Progressive(t) => pair(progressive(t.leaves(data), 0), leaf(uint(t.elements(data).len() as u64))),
            Container(f) => { let d = depth(f.len()); full(f.iter().zip(self.fields(data)).map(|(x, b)| x.1.tree(b)).collect(), d) }
            ProgressiveContainer(f) => {
                let mut nodes: Vec<Node> = (0..=f.last().unwrap().2).map(|_| leaf(H::default())).collect();
                let mut active = [0u8; 32];
                for (x, b) in f.iter().zip(self.fields(data)) { nodes[x.2 as usize] = x.1.tree(b); active[x.2 as usize / 8] |= 1 << (x.2 % 8); }
                pair(progressive(nodes, 0), leaf(chunk(&active)))
            }
        }
    }
    /// Integers (up to 8 bytes) are packed into chunks; anything else gets a leaf each.
    fn packed(&self) -> bool { matches!(self, Fixed(n) if *n <= 8) }
    fn per_chunk(&self, n: usize) -> usize { if self.packed() { (n * self.size().unwrap()).div_ceil(32) } else { n } }
    fn leaves(&self, data: &[u8]) -> Vec<Node> { if self.packed() { chunks(data) } else { self.elements(data).into_par_iter().map(|e| self.tree(e)).collect() } }
}
/// Joins encoded fields or elements; the flag marks those of varying size, which go behind offsets.
pub fn join(parts: &[(Vec<u8>, bool)]) -> Vec<u8> {
    let mut at: usize = parts.iter().map(|(b, v)| if *v { 4 } else { b.len() }).sum();
    let (mut head, mut tail) = (Vec::<u8>::new(), Vec::<u8>::new());
    for (b, varies) in parts {
        if *varies { head.extend((at as u32).to_le_bytes()); at += b.len(); tail.extend(b) } else { head.extend(b) }
    }
    head.extend(tail); head
}
fn offset(data: &[u8], at: usize) -> usize { u32::from_le_bytes(data[at..at + 4].try_into().unwrap()) as usize }
fn chunks(data: &[u8]) -> Vec<Node> { data.chunks(32).map(|c| leaf(chunk(c))).collect() }
fn depth(n: usize) -> u32 { n.max(1).next_power_of_two().ilog2() }
fn full(mut nodes: Vec<Node>, depth: u32) -> Node {
    let mut zero = H::default();
    for _ in 0..depth {
        if nodes.len() % 2 == 1 { nodes.push(leaf(zero)) }
        let mut it = nodes.into_iter(); let mut up = Vec::with_capacity(it.len() / 2);
        while let (Some(a), Some(b)) = (it.next(), it.next()) { up.push(pair(a, b)) }
        nodes = up; zero = hash(&zero, &zero);
    }
    nodes.pop().unwrap_or(leaf(zero))
}
fn progressive(mut nodes: Vec<Node>, depth: u32) -> Node {
    if nodes.is_empty() { return leaf(H::default()) }
    let rest = nodes.split_off(nodes.len().min(1 << depth));
    pair(full(nodes, depth), progressive(rest, depth + 2))
}

impl Node {
    /// The node at `gindex`. Panics if it is inside a leaf or padding.
    pub fn at(&self, gindex: u64) -> &Node {
        (0..gindex.ilog2()).rev().fold(self, |n, i| { let k = n.kids.as_ref().expect("no such node"); if gindex >> i & 1 == 1 { &k.1 } else { &k.0 } })
    }
    /// Proof for `branch_root`.
    pub fn branch(&self, gindex: u64) -> Vec<H> { (0..gindex.ilog2()).map(|i| self.at(gindex >> i ^ 1).root).collect() }
    /// Proof for `multiproof_root`; `leaves` go from left to right.
    pub fn multiproof(&self, leaves: &[u64]) -> Vec<H> {
        fn walk(n: &Node, g: u64, leaves: &[u64], out: &mut Vec<H>) {
            match leaves { [] => return out.push(n.root), [at] if *at == g => return, _ => {} }
            let k = n.kids.as_ref().expect("no such node");
            let (a, b) = leaves.split_at(leaves.iter().take_while(|l| is_left(**l, g).expect("leaf out of place")).count());
            walk(&k.0, 2 * g, a, out); walk(&k.1, 2 * g + 1, b, out);
        }
        let mut out = vec![]; walk(self, 1, leaves, &mut out); out
    }
}
