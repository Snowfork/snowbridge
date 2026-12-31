//! For every slot of the epochs a relayer has followed: the share of core stake on duty that voted for one block,
//! after the first block that carries those votes and in the end. Usage: slots <relayer work folder> <blocks folder>
//! The blocks folder has `<slot>.json` from /eth/v2/beacon/blocks/<slot>; empty slots have no such file.
use codec::DecodeAll;
use pq_light_client::*;
use pq_proofs::{SlotVotes, capture::add_votes};
use std::{collections::{BTreeMap, BTreeSet}, fs};
fn main() {
    let a: Vec<String> = std::env::args().collect(); let get = |n: String| fs::read(format!("{}/{n}.scale", a[1])).ok();
    let cfg = Config::decode_all(&mut &get("config".into()).unwrap()[..]).unwrap(); let spe = cfg.slots_per_epoch;
    let blocks: BTreeMap<u64, serde_json::Value> = fs::read_dir(&a[2]).unwrap().filter_map(|f| { let p = f.unwrap().path(); let s = p.file_stem()?.to_str()?.parse().ok()?;
        let mut v: serde_json::Value = serde_json::from_slice(&fs::read(&p).ok()?).ok()?; Some((s, v.get_mut("data")?["message"].take())) }).collect();
    let last = *blocks.keys().max().unwrap();
    for e in blocks.keys().map(|s| s / spe).collect::<BTreeSet<_>>() {
        let Some(st) = get(format!("store-{e}")).map(|b| Store::decode_all(&mut &b[..]).unwrap()) else { continue };
        let duties = |x| (x == e).then(|| (st.seed, st.members.iter().map(|m| m.index).chain(st.orbit.iter().copied()).collect()));
        let (mut votes, mut first) = (BTreeMap::<u64, SlotVotes>::new(), BTreeMap::new());
        let share = |s: u64, v: &SlotVotes| { let duty: BTreeMap<u32, u64> = st.on_duty(&cfg, s).into_iter().map(|p| (st.members[p].index, st.members[p].effective_balance)).collect(); let total: u64 = duty.values().sum();
            let mut by = BTreeMap::<_, (BTreeSet<u32>, usize)>::new(); for (d, w) in v { let x = by.entry(d.beacon_block_root.0).or_default(); x.1 += 1; x.0.extend(w.keys().filter(|i| duty.contains_key(i))) }
            by.values().map(|(w, kinds)| (100.0 * w.iter().map(|i| duty[i]).sum::<u64>() as f64 / total as f64, w.len(), duty.len(), *kinds)).max_by(|a, b| a.0.total_cmp(&b.0)).unwrap() };
        for (s, b) in blocks.range(e * spe..(e + 2) * spe) {
            add_votes(&cfg, b, duties, &mut votes);
            for (v, x) in &votes { first.entry(*v).or_insert_with(|| (*s, share(*v, x).0)); }
        }
        let full = (e + 1) * spe + 4 <= last; let all: Vec<(u64, (f64, usize, usize, usize))> = votes.iter().map(|(s, v)| (*s, share(*s, v))).collect();
        let pass = |f: &dyn Fn(&u64, f64) -> f64| all.iter().filter(|(s, x)| f(s, x.0) * 3.0 >= 200.0).count();
        println!("epoch {e}{}: {} slots with a block, {} with votes; {} pass on the first block's votes, {} in the end", if full { "" } else { " (unfinished)" }, blocks.range(e * spe..(e + 1) * spe).count(), all.len(), pass(&|s, _| first[s].1), pass(&|_, x| x));
        println!("  {}", all.iter().map(|(s, x)| format!("{}:{:.0}→{:.0}%", s % spe, first[s].1, x.0)).collect::<Vec<_>>().join(" "));
        println!("  core members on duty {} to {}; at most {} kinds of vote for a block", all.iter().map(|x| x.1.2).min().unwrap(), all.iter().map(|x| x.1.2).max().unwrap(), all.iter().map(|x| x.1.3).max().unwrap());
    }
}
