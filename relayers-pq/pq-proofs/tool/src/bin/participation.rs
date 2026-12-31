//! Would the one-slot rule have worked on mainnet? Takes the validators PQ Orbit would put in the core (largest
//! balances first) and today's real votes, and finds the share of each slot's core stake that voted for one block.
//!   participation votes <state.ssz> <votes dir, from fetch_votes.sh>
//!   participation check <state.ssz> <committees.json> <prev_randao hex>     our committees against a node's
//!   participation churn <state.ssz> <later state.ssz>
//! Balances are those of the state, also for older epochs; activity is that of the epoch.
use pq_light_client::{B, seed};
use rayon::prelude::*;
use serde_json::Value;
use sha2::{Digest, Sha256};
use std::{cmp::Reverse, collections::{BTreeMap, HashMap}, fs};
const CORE: usize = 7168; const SPE: u64 = 32; const FAR: u64 = u64::MAX;

fn u(b: &[u8]) -> u64 { u64::from_le_bytes(b[..8].try_into().unwrap()) }
fn num(v: &Value) -> u64 { v.as_str().unwrap().parse().unwrap() }
fn bytes(v: &Value) -> Vec<u8> { hex::decode(&v.as_str().unwrap()[2..]).unwrap() }
fn bits(v: &Value) -> Vec<bool> { bytes(v).iter().flat_map(|b| (0..8).map(move |i| b >> i & 1 == 1)).collect() }
struct Validator { balance: u64, slashed: bool, from: u64, until: u64 }
struct State { epoch: u64, validators: Vec<Validator>, mixes: Vec<u8> }
fn state(path: &str) -> State {
    let s = fs::read(path).unwrap(); let off = |o: usize| u32::from_le_bytes(s[o..o + 4].try_into().unwrap()) as usize;
    let o = 8 + 32 + 8 + 16 + 112 + 2 * 8192 * 32 + 4 + 72 + 4 + 8; // offset of `validators`
    let validators = s[off(o)..off(o + 4)].chunks(121).map(|v| Validator { balance: u(&v[80..]), slashed: v[88] == 1, from: u(&v[97..]), until: u(&v[105..]) }).collect();
    State { epoch: u(&s[40..]) / SPE, validators, mixes: s[o + 8..o + 8 + 65536 * 32].to_vec() }
}
impl State {
    fn active(&self, e: u64) -> Vec<u32> { (0..self.validators.len() as u32).filter(|i| { let v = &self.validators[*i as usize]; v.from <= e && e < v.until }).collect() }
    /// The core of an epoch, by EIP-8558's rule. Ties go by a hash, as in the spec, though not the same one.
    fn core(&self, e: u64) -> Vec<u32> {
        let mut r: Vec<_> = self.active(e).into_iter().filter(|i| !self.validators[*i as usize].slashed && (e < self.epoch || self.validators[*i as usize].until == FAR))
            .map(|i| (Reverse(self.validators[i as usize].balance), <[u8; 32]>::from(Sha256::digest(i.to_le_bytes())), i)).collect();
        r.sort(); r.truncate(CORE); r.into_iter().map(|x| x.2).collect()
    }
    /// All committees of an epoch, 64 per slot. `mix` is the final RANDAO mix of two epochs before.
    fn committees(&self, e: u64, mix: &[u8]) -> Vec<Vec<u32>> {
        let mut list = self.active(e); slot_verify::shuffle(&mut list, &seed(e, &B(mix.try_into().unwrap())).0, 90);
        let (n, k) = (list.len() as u64, 64 * SPE); assert!(n / SPE / 128 >= 64);
        (0..k).map(|i| list[(n * i / k) as usize..(n * (i + 1) / k) as usize].to_vec()).collect()
    }
}
struct Slot { core: f64, all: f64, signatures: usize, groups: usize }

fn epoch(st: &State, dir: &str, e: u64) -> Vec<Slot> {
    let block = |s: u64| -> Option<Value> { let v: Value = serde_json::from_slice(&fs::read(format!("{dir}/{s}.json")).unwrap_or_else(|_| panic!("no file for slot {s}"))).unwrap(); v.get("slot").is_some().then_some(v) };
    // A block's prev_randao is the mix before it: at the start of epoch e - 1, the final one of e - 2.
    let mix = bytes(&((e - 1) * SPE..(e - 1) * SPE + 4).find_map(block).expect("no block at the start of the epoch before")["prev_randao"]);
    if e - 2 + 65536 > st.epoch { assert_eq!(mix, st.mixes[((e - 2) % 65536) as usize * 32..][..32], "epoch {e}: mix"); }
    let committees = st.committees(e, &mix);
    let mut core = vec![false; st.validators.len()]; for i in st.core(e) { core[i as usize] = true }
    let blocks: Vec<Value> = (e * SPE..e * SPE + 37).filter_map(block).collect();
    // A block's root is the next one's parent root.
    let root_slot: HashMap<&str, u64> = blocks.windows(2).map(|w| (w[1]["parent_root"].as_str().unwrap(), num(&w[0]["slot"]))).collect();
    let mut votes: Vec<BTreeMap<u32, &str>> = vec![BTreeMap::new(); SPE as usize]; let mut data: Vec<BTreeMap<&str, Vec<String>>> = vec![BTreeMap::new(); SPE as usize];
    for a in blocks.iter().flat_map(|b| b["attestations"].as_array().unwrap()) {
        let slot = num(&a["data"]["slot"]); if slot / SPE != e { continue }
        let (k, root) = ((slot % SPE) as usize, a["data"]["beacon_block_root"].as_str().unwrap());
        // Without the committee index, which PQ votes don't have per committee.
        let d = format!("{} {}", a["data"]["source"], a["data"]["target"]); let known = data[k].entry(root).or_default(); if !known.contains(&d) { known.push(d) }
        // Before Electra, each attestation was for the one committee in its data.
        let on = if a["committee_bits"].is_null() { let c = num(&a["data"]["index"]) as usize; (0..64).map(|i| i == c).collect() } else { bits(&a["committee_bits"]) }; let who: Vec<u32> = (0..64).filter(|c| on[*c]).flat_map(|c| committees[k * 64 + c].iter().copied()).collect();
        let b = bits(&a["aggregation_bits"]); assert_eq!(b.iter().rposition(|x| *x), Some(who.len()), "epoch {e}: committee sizes");
        for (i, _) in who.iter().zip(&b).filter(|x| *x.1) { votes[k].entry(*i).or_insert(root); }
    }
    (0..SPE as usize).map(|k| {
        let duty: Vec<u32> = committees[k * 64..(k + 1) * 64].iter().flatten().copied().collect(); let weight = |i: &u32| st.validators[*i as usize].balance;
        // The confirmed block must be in this epoch, so that its state has the next core.
        let best = |only_core: bool| {
            let total: u64 = duty.iter().filter(|i| !only_core || core[**i as usize]).map(weight).sum(); let mut by = HashMap::<&str, u64>::new();
            for (i, r) in &votes[k] { if (!only_core || core[*i as usize]) && root_slot.get(r).is_some_and(|s| s / SPE == e) { *by.entry(r).or_default() += weight(i) } }
            by.into_iter().max_by_key(|x| x.1).map_or((0.0, ""), |(r, w)| (w as f64 / total as f64, r))
        };
        let (share, root) = best(true);
        let mut w: Vec<u64> = votes[k].iter().filter(|(i, r)| core[**i as usize] && **r == root).map(|x| weight(x.0)).collect(); w.sort_by_key(|x| Reverse(*x));
        let total: u64 = duty.iter().filter(|i| core[**i as usize]).map(weight).sum(); let mut sum = 0;
        let signatures = if share * 3.0 >= 2.0 { w.iter().take_while(|x| { let go = sum * 3 < total * 2; sum += **x; go }).count() } else { 0 };
        Slot { core: share, all: best(false).0, signatures, groups: data[k].get(root).map_or(0, Vec::len) }
    }).collect()
}
fn summary(name: &str, all: &[(u64, Vec<Slot>)]) {
    let slots: Vec<&Slot> = all.iter().flat_map(|x| &x.1).collect(); if slots.is_empty() { return }
    let share = |f: &dyn Fn(&Slot) -> bool| 100.0 * slots.iter().filter(|s| f(s)).count() as f64 / slots.len() as f64;
    let mut core: Vec<f64> = slots.iter().map(|s| s.core).collect(); core.sort_by(f64::total_cmp); let at = |q: f64| 100.0 * core[((core.len() - 1) as f64 * q) as usize];
    let passing: Vec<usize> = all.iter().map(|x| x.1.iter().filter(|s| s.core * 3.0 >= 2.0).count()).collect();
    let first: Vec<usize> = all.iter().filter_map(|x| x.1.iter().position(|s| s.core * 3.0 >= 2.0)).collect();
    println!("{name}: {} epochs, {} slots", all.len(), slots.len());
    println!("  slots at two-thirds of core stake: {:.1}%; at one-third: {:.1}%; two-thirds of all stake: {:.1}%", share(&|s| s.core * 3.0 >= 2.0), share(&|s| s.core * 3.0 >= 1.0), share(&|s| s.all * 3.0 >= 2.0));
    println!("  core share per slot: median {:.1}%, 10th percentile {:.1}%, 1st {:.1}%, lowest {:.1}%", at(0.5), at(0.1), at(0.01), at(0.0));
    println!("  epochs with no slot at two-thirds: {}, at one-third: {}; fewest passing slots in an epoch: {}; latest first passing slot: {}", passing.iter().filter(|p| **p == 0).count(), all.iter().filter(|x| x.1.iter().all(|s| s.core * 3.0 < 1.0)).count(), passing.iter().min().unwrap(), first.iter().max().map_or("-".into(), |f| f.to_string()));
    println!("  signatures used: at most {}; kinds of vote for one block: at most {}", slots.iter().map(|s| s.signatures).max().unwrap(), slots.iter().map(|s| s.groups).max().unwrap());
}
fn main() {
    let a: Vec<String> = std::env::args().skip(1).collect(); let a: Vec<&str> = a.iter().map(String::as_str).collect();
    match a[..] {
        ["votes", st, dir] => {
            let st = state(st); let epochs: Vec<u64> = fs::read_to_string(format!("{dir}/epochs")).unwrap().lines().map(|l| l.parse().unwrap()).collect();
            let all: Vec<(u64, Vec<Slot>)> = epochs.par_iter().map(|e| (*e, epoch(&st, dir, *e))).collect();
            for (e, s) in &all { println!("epoch {e}: {:2} of 32 slots pass, best {:5.1}%, mean {:5.1}%, all stake mean {:5.1}%", s.iter().filter(|s| s.core * 3.0 >= 2.0).count(), 100.0 * s.iter().map(|s| s.core).fold(0.0, f64::max), 100.0 * s.iter().map(|s| s.core).sum::<f64>() / 32.0, 100.0 * s.iter().map(|s| s.all).sum::<f64>() / 32.0) }
            let (may, rest): (Vec<_>, Vec<_>) = all.into_iter().partition(|x| x.0 < 201_000); let (dec, random): (Vec<_>, Vec<_>) = rest.into_iter().partition(|x| (411_435..=411_484).contains(&x.0));
            summary("random sample", &random); summary("December 2025", &dec); summary("May 2023", &may);
        }
        ["check", st, file, mix] => {
            let st = state(st); let v: Value = serde_json::from_slice(&fs::read(file).unwrap()).unwrap(); let v = v["data"].as_array().unwrap(); let e = num(&v[0]["slot"]) / SPE;
            let ours = st.committees(e, &hex::decode(mix.trim_start_matches("0x")).unwrap()); assert_eq!(v.len(), ours.len());
            for c in v { let who: Vec<u32> = c["validators"].as_array().unwrap().iter().map(|x| num(x) as u32).collect(); assert_eq!(who, ours[(num(&c["slot"]) % SPE * 64 + num(&c["index"])) as usize]) }
            println!("epoch {e}: all {} committees match the node's", v.len());
        }
        ["churn", x, y] => {
            let (x, y) = (state(x), state(y)); let table = |s: &State| s.core(s.epoch + 1).into_iter().map(|i| (i, s.validators[i as usize].balance)).collect::<BTreeMap<_, _>>(); let (p, q) = (table(&x), table(&y));
            let joined = q.keys().filter(|i| !p.contains_key(i)).count(); let resized = q.iter().filter(|(i, b)| p.get(i).is_some_and(|o| o != *b)).count();
            println!("epoch {} to {}: {joined} core members replaced, {resized} with another balance, so {} records to send; core balances {} to {} ETH", x.epoch, y.epoch, joined + resized, q.values().min().unwrap() / 1_000_000_000, q.values().max().unwrap() / 1_000_000_000);
        }
        _ => { eprintln!("usage: participation votes <state> <dir> | check <state> <committees.json> <mix> | churn <state> <state>"); std::process::exit(2) }
    }
}
