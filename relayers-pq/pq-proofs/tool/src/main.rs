//! Builds and checks the light client's inputs. Output: SCALE for the pallet, JSON to read.
//!   pq-proofs build <capture dir> <out dir> [--one-third]
//!   pq-proofs mainnet <pre-Gloas state.ssz> <out dir> [--one-third]     made-up update at mainnet size
//!   pq-proofs verify <out dir>                                          replays the files as the pallet would
use codec::{DecodeAll, Encode};
use pq_light_client::*;
use pq_proofs::{capture, mainnet};
use std::{fs, time::Instant};

fn read<X: DecodeAll>(path: String) -> X { X::decode_all(&mut &fs::read(&path).unwrap_or_else(|e| panic!("{path}: {e}"))[..]).expect("valid SCALE") }
fn verify(dir: &str) {
    let ms = |t: Instant| t.elapsed().as_secs_f64() * 1e3; let kib = |n: usize| n as f64 / 1024.0;
    let cfg: Config = read(format!("{dir}/config.scale")); let snapshot: CoreSnapshot = read(format!("{dir}/snapshot.scale"));
    let t = Instant::now(); let mut store = Store::new(&cfg, &snapshot).expect("snapshot");
    println!("snapshot: epoch {}, {} core members, {:.1} KiB, checked in {:.1} ms", store.epoch, store.members.len(), kib(snapshot.encoded_size()), ms(t));
    let mut files: Vec<String> = fs::read_dir(dir).unwrap().map(|e| e.unwrap().file_name().into_string().unwrap()).filter(|n| n.starts_with("update-") && n.ends_with(".scale")).collect();
    files.sort();
    for f in files {
        let u: Update = read(format!("{dir}/{f}"));
        let t = Instant::now(); store.verify_slot(&cfg, &u.confirmation).expect("confirmation"); let votes = ms(t);
        let t = Instant::now(); let fin = store.apply(&cfg, &u).expect("update"); let all = ms(t);
        println!("{f}: accepted, finalized slot {}, core table now at epoch {}. {:.1} KiB (votes {:.1}, finality {:.1}, next core {:.1}), native {all:.1} ms, of which slot check {votes:.1} ms",
            fin.map_or("-".into(), |h| h.slot.to_string()), store.epoch, kib(u.encoded_size()), kib(u.confirmation.encoded_size()), kib(u.finality.encoded_size()), kib(u.next_core.encoded_size()));
    }
    println!("core table and committee data to store: {:.1} KiB", kib(store.encoded_size()));
}
fn main() {
    let a: Vec<String> = std::env::args().skip(1).collect(); let a: Vec<&str> = a.iter().map(String::as_str).collect();
    let threshold = if a.contains(&"--one-third") { (1, 3) } else { (2, 3) };
    let (out, (cfg, snapshot, updates, messages)) = match a[..] {
        ["build", from, out, ..] => (out, capture::build(from, threshold)),
        ["mainnet", from, out, ..] => (out, mainnet::build(from, threshold, 56, 200)),
        ["verify", dir] => return verify(dir),
        _ => { eprintln!("usage: pq-proofs build <capture> <out> [--one-third] | mainnet <state.ssz> <out> [--one-third] | verify <out>"); std::process::exit(2) }
    };
    fs::create_dir_all(out).unwrap();
    for f in fs::read_dir(out).unwrap() { let p = f.unwrap().path(); if p.file_name().unwrap().to_str().unwrap().starts_with("update-") { fs::remove_file(p).unwrap() } }
    fn save<X: Encode + serde::Serialize>(p: String, x: &X) { fs::write(format!("{p}.scale"), x.encode()).unwrap(); fs::write(format!("{p}.json"), serde_json::to_vec(x).unwrap()).unwrap() }
    save(format!("{out}/config"), &cfg); save(format!("{out}/snapshot"), &snapshot);
    if !messages.is_empty() { 
        save(format!("{out}/message-proofs"), &messages);
        let roots: Vec<_> = messages.iter().map(|m| &m.receipts_root).collect(); fs::write(format!("{out}/receipts-roots.json"), serde_json::to_vec(&roots).unwrap()).unwrap();
    }
    for u in &updates { save(format!("{out}/update-{:08}", u.confirmation.attested_header.slot / cfg.slots_per_epoch), u) }
    assert!(!updates.is_empty(), "no slot passes the vote rule");
    verify(out);
}
