//! Relays PQ Orbit finality and core changes from a beacon node to the pallet on BridgeHub.
//!   pq-relayer checkpoint <work dir> <raw chain spec> <output spec> --beacon <url>.. [--one-third]
//!   pq-relayer import <pq-proofs output> <work dir> <raw chain spec> <output spec>     checkpoint and updates from files
//!   pq-relayer submit <work dir> [--node <ws url>] [--key <secret uri>]                sends the saved updates only
//!   pq-relayer run <work dir> --beacon <url>.. [--node <ws url>] [--key <secret uri>]
mod beacon;
mod build;
mod submit;
use beacon::{Beacon, Res};

pub fn log(s: &str) {
    let t = std::time::SystemTime::now().duration_since(std::time::UNIX_EPOCH).unwrap().as_secs() % 86400;
    println!("{:02}:{:02}:{:02} {s}", t / 3600, t / 60 % 60, t % 60);
}
fn main() -> Res<()> {
    let (mut words, mut urls, mut node, mut key, mut threshold) = (vec![], vec![], "ws://127.0.0.1:9944".to_string(), "//Alice".to_string(), (2, 3));
    let mut args = std::env::args().skip(1);
    while let Some(a) = args.next() {
        let mut value = || args.next().ok_or(format!("{a} needs a value"));
        match a.as_str() { "--beacon" => urls.push(value()?.trim_end_matches('/').to_string()), "--node" => node = value()?, "--key" => key = value()?, "--one-third" => threshold = (1, 3), _ => words.push(a) }
    }
    let beacon = Beacon::new(urls)?;
    let signer = || -> Res<_> { Ok(subxt_signer::sr25519::Keypair::from_uri(&key.parse()?)?) };
    match words.iter().map(String::as_str).collect::<Vec<_>>()[..] {
        ["checkpoint", dir, from, to] => {
            let mut spec = serde_json::from_slice(&std::fs::read(from)?)?;
            let (cfg, snapshot) = build::checkpoint(&beacon, dir, threshold)?;
            submit::add_checkpoint(&mut spec, &cfg, &snapshot)?;
            std::fs::write(to, serde_json::to_vec(&spec)?)?;
            log(&format!("checkpoint at slot {}, {} core members", snapshot.header.slot, snapshot.set.members.len())); Ok(())
        }
        ["import", from, dir, spec, to] => {
            let mut spec = serde_json::from_slice(&std::fs::read(spec)?)?;
            let (cfg, snapshot) = build::import(from, dir)?;
            submit::add_checkpoint(&mut spec, &cfg, &snapshot)?;
            Ok(std::fs::write(to, serde_json::to_vec(&spec)?)?)
        }
        ["submit", dir] => tokio::runtime::Runtime::new()?.block_on(submit::run(&node, dir, signer()?)),
        ["run", dir] => {
            let signer = signer()?;
            let work = dir.to_string();
            // The builder keeps going while BridgeHub is down. If it gives up, saved updates are still sent.
            std::thread::spawn(move || {
                let (mut failures, mut reached) = (0, None);
                while let Err(e) = build::run(&beacon, &work) {
                    let now = build::latest_store(&work).ok().flatten();
                    if now != reached { (failures, reached) = (0, now) }
                    failures += 1; log(&format!("builder: {e}"));
                    if failures >= 100 { log("builder: giving up after 100 failures in a row"); return }
                    std::thread::sleep(std::time::Duration::from_secs(6));
                }
            });
            tokio::runtime::Runtime::new()?.block_on(submit::run(&node, dir, signer))
        }
        _ => { eprintln!("usage: pq-relayer import <pq-proofs output> <work dir> <raw spec> <output spec> | submit <work dir> [--node <ws url>] [--key <secret uri>] | checkpoint <work dir> <raw spec> <output spec> --beacon <url>.. [--one-third] | run <work dir> --beacon <url>.. [--node <ws url>] [--key <secret uri>]"); std::process::exit(2) }
    }
}
