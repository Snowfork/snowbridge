//! Verifies every core and orbit vote in devnet captures, checks tampering is caught, then times
//! mainnet-sized batches natively and in WebAssembly, on one thread.
//! Usage: bench <slot_verify_wasm.wasm> <capture dir>...
use serde_json::Value;
use sha2::{Digest, Sha256};
use slot_verify::{MSG, PK, RECORD, SIG, count_valid};
use std::{collections::HashSet, fs, time::Instant};
use wasmtime::{Engine, Instance, Module, Store};
type H = [u8; 32];
fn h(a: &[u8], b: &[u8]) -> H { Sha256::new().chain_update(a).chain_update(b).finalize().into() }
fn hx(v: &Value) -> Vec<u8> { hex::decode(&v.as_str().unwrap()[2..]).unwrap() }
fn num(v: &Value) -> u64 { v.as_str().unwrap().parse().unwrap() }
fn u(n: u64) -> H { let mut o = [0; 32]; o[..8].copy_from_slice(&n.to_le_bytes()); o }
fn load(p: String) -> Value { serde_json::from_slice::<Value>(&fs::read(&p).expect(&p)).unwrap()["data"].take() }
fn bits(v: &Value) -> Vec<bool> { hx(v).iter().flat_map(|b| (0..8).map(move |i| b >> i & 1 == 1)).collect() }
fn data_root(d: &Value) -> H {
    let cp = |c: &Value| h(&u(num(&c["epoch"])), &hx(&c["root"]));
    let z = h(&[0; 32], &[0; 32]);
    let l = h(&h(&u(num(&d["slot"])), &u(num(&d["index"]))), &h(&hx(&d["beacon_block_root"]), &cp(&d["source"])));
    h(&l, &h(&h(&cp(&d["target"]), &[0; 32]), &z))
}
fn stats(mut t: Vec<f64>) -> (f64, f64) { t.sort_by(f64::total_cmp); (t[t.len() / 2], t[t.len() * 95 / 100]) }
fn main() {
    let a: Vec<String> = std::env::args().skip(1).collect();
    let (mut recs, mut seen) = (Vec::<u8>::new(), HashSet::new());
    for dir in &a[1..] {
        let spec = load(format!("{dir}/spec.json")); let spe = num(&spec["SLOTS_PER_EPOCH"]);
        let gvr = hx(&load(format!("{dir}/genesis.json"))["genesis_validators_root"]);
        let mut slots: Vec<u64> = fs::read_dir(format!("{dir}/states")).unwrap()
            .filter_map(|e| e.unwrap().file_name().to_str()?.strip_suffix(".json")?.parse().ok()).collect();
        slots.sort();
        let st = load(format!("{dir}/states/{}.json", slots.last().unwrap()));
        let mut ver = hx(&st["fork"]["current_version"]); ver.resize(32, 0);
        let mut dom = hx(&spec["DOMAIN_BEACON_ATTESTER"]); dom.extend_from_slice(&h(&ver, &gvr)[..28]);
        let (mut n, mut good) = (0, 0);
        for s in &slots {
            let b = load(format!("{dir}/blocks/{s}.json"));
            for at in b["message"]["body"]["attestations"].as_array().unwrap() {
                let d = &at["data"]; let vs = num(&d["slot"]);
                let Ok(raw) = fs::read(format!("{dir}/duties/{}.json", vs / spe)) else { continue };
                let duties: Value = serde_json::from_slice(&raw).unwrap();
                let cb = bits(&at["committee_bits"]); let mut mem = vec![];
                let mut cs: Vec<&Value> = duties["data"].as_array().unwrap().iter().filter(|c| num(&c["slot"]) == vs).collect();
                cs.sort_by_key(|c| num(&c["index"]));
                for c in cs { if cb[num(&c["index"]) as usize] { mem.extend(c["validators"].as_array().unwrap().iter().map(num)) } }
                let mut who: Vec<u64> = mem.iter().zip(bits(&at["aggregation_bits"])).filter(|x| x.1).map(|x| *x.0).collect();
                who.sort(); // signatures are in validator index order
                let sigs = at["signature"].as_array().unwrap(); assert_eq!(who.len(), sigs.len());
                let root = h(&data_root(d), &dom);
                for (v, sig) in who.iter().zip(sigs) {
                    let mut r = hx(&st["validators"][*v as usize]["pubkey"]); assert_eq!(r.len(), PK);
                    r.extend_from_slice(&root); r.extend(hx(sig)); assert_eq!(r.len(), RECORD);
                    n += 1; good += count_valid(&r); if seen.insert(r.clone()) { recs.extend(r) }
                }
            }
        }
        println!("{dir}: {good} of {n} votes have a valid signature"); assert_eq!(good, n);
    }
    let total = recs.len() / RECORD; println!("{total} distinct votes");
    let one = &recs[..RECORD]; let mut caught = 0; let probe = [0, 20, PK, PK + MSG - 1, PK + MSG, PK + MSG + 4, PK + MSG + 24, RECORD - 1];
    for p in probe { let mut t = one.to_vec(); t[p] ^= 1; caught += 1 - count_valid(&t); }
    let mut swap = one.to_vec(); swap[..PK].copy_from_slice(&recs[RECORD..RECORD + PK]);
    println!("tampered votes rejected: {caught} of {}; another validator's key rejected: {}", probe.len(), count_valid(&swap) == 0);
    assert!(caught as usize == probe.len() && count_valid(&swap) == 0);
    let engine = Engine::default(); let module = Module::from_file(&engine, &a[0]).unwrap();
    let mut store = Store::new(&engine, ()); let inst = Instance::new(&mut store, &module, &[]).unwrap();
    let buf = inst.get_typed_func::<(), u32>(&mut store, "buf").unwrap().call(&mut store, ()).unwrap() as usize;
    let run = inst.get_typed_func::<u32, u32>(&mut store, "run").unwrap(); let mem = inst.get_memory(&mut store, "memory").unwrap();
    println!("{:>5} {:>9} {:>22} {:>22}", "sigs", "KiB sigs", "native ms med/p95", "wasm ms med/p95");
    for k in [73usize, 147, 159, 224] {
        if k > total { println!("{k}: not enough votes"); continue }
        let d = &recs[..k * RECORD]; mem.write(&mut store, buf, d).unwrap(); let (mut x, mut y) = (vec![], vec![]);
        for _ in 0..200 {
            let t = Instant::now(); assert_eq!(count_valid(std::hint::black_box(d)) as usize, k); x.push(t.elapsed().as_secs_f64() * 1e3);
            let t = Instant::now(); assert_eq!(run.call(&mut store, d.len() as u32).unwrap() as usize, k); y.push(t.elapsed().as_secs_f64() * 1e3);
        }
        let ((a, b), (c, e)) = (stats(x), stats(y)); println!("{k:>5} {:>9} {a:>12.2} /{b:>7.2} {c:>12.2} /{e:>7.2}", k * SIG / 1024);
    }
    // Shuffle must agree with the clients' duty lists.
    for dir in &a[1..] {
        let spec = load(format!("{dir}/spec.json")); let (spe, nv) = (num(&spec["SLOTS_PER_EPOCH"]), num(&spec["EPOCHS_PER_HISTORICAL_VECTOR"]));
        let s0: u64 = fs::read_dir(format!("{dir}/states")).unwrap().filter_map(|e| e.unwrap().file_name().to_str()?.strip_suffix(".json")?.parse().ok()).max().unwrap();
        let st = load(format!("{dir}/states/{s0}.json")); let e = s0 / spe;
        let set = st["attesting_sets"].as_array().unwrap().iter().find(|x| num(&x["epoch"]) == e).unwrap();
        let mut l: Vec<u32> = ["core", "orbit"].iter().flat_map(|k| set[k].as_array().unwrap().iter().map(|v| num(v) as u32)).collect(); l.sort();
        let mix = hx(&st["randao_mixes"][((e + nv - num(&spec["MIN_SEED_LOOKAHEAD"]) - 1) % nv) as usize]);
        let mut pre = hx(&spec["DOMAIN_BEACON_ATTESTER"]); pre.extend(e.to_le_bytes()); slot_verify::shuffle(&mut l, &h(&pre, &mix), num(&spec["SHUFFLE_ROUND_COUNT"]) as u8);
        let mut d: Vec<Value> = load(format!("{dir}/duties/{e}.json")).as_array().unwrap().clone(); d.sort_by_key(|c| (num(&c["slot"]), num(&c["index"])));
        let want: Vec<u32> = d.iter().flat_map(|c| c["validators"].as_array().unwrap().iter().map(|v| num(v) as u32).collect::<Vec<_>>()).collect();
        println!("shuffle matches clients, epoch {e}: {}", l == want); assert_eq!(l, want);
    }
    let table: Vec<u8> = (0..7168 * slot_verify::MEMBER).map(|i| (i * 31 % 251) as u8).collect(); mem.write(&mut store, buf, &table).unwrap();
    let word = |b: [u8; 32]| u32::from_le_bytes(b[..4].try_into().unwrap());
    let (ws, wt, wh) = (inst.get_typed_func::<(), u32>(&mut store, "shuffle").unwrap(), inst.get_typed_func::<u32, u32>(&mut store, "table_root").unwrap(), inst.get_typed_func::<u32, u32>(&mut store, "hashes").unwrap());
    let mut nodes = vec![[0u8; 32]; 8192]; let mut t: [Vec<f64>; 6] = Default::default();
    let mut time = |i: usize, f: &mut dyn FnMut() -> u32| { let s = Instant::now(); let r = f(); t[i].push(s.elapsed().as_secs_f64() * 1e3); r };
    for _ in 0..50 {
        let x = time(0, &mut || { let mut l: Vec<u32> = (0..8192).collect(); slot_verify::shuffle(&mut l, &[9; 32], 90); l[0] ^ l[8191] << 16 });
        assert_eq!(x, time(1, &mut || ws.call(&mut store, ()).unwrap()));
        let x = time(2, &mut || word(slot_verify::table_root(&table, &mut nodes))); assert_eq!(x, time(3, &mut || wt.call(&mut store, table.len() as u32).unwrap()));
        let x = time(4, &mut || word(slot_verify::hash_chain(100_000))); assert_eq!(x, time(5, &mut || wh.call(&mut store, 100_000).unwrap()));
    }
    for (i, n) in ["shuffle of 8,192", "root of 7,168-member table", "100,000 SHA-256 pair hashes"].iter().enumerate() {
        println!("{n}: native {:.2} ms, wasm {:.2} ms (medians)", stats(t[2 * i].clone()).0, stats(t[2 * i + 1].clone()).0);
    }
}
