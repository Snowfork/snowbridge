//! Times decoding and applying an update, native and in WebAssembly, on one thread.
//! Usage: light-client-bench <light_client_wasm.wasm> <proof dir> <update name>
use codec::Decode;
use pq_light_client::*;
use std::time::Instant;
fn main() {
    let a: Vec<String> = std::env::args().skip(1).collect(); let read = |n: &str| std::fs::read(format!("{}/{n}.scale", a[1])).unwrap();
    let boot = [read("config"), read("snapshot")].concat(); let update = read(&a[2]);
    let (cfg, snap) = <(Config, CoreSnapshot)>::decode(&mut &boot[..]).unwrap(); let store = Store::new(&cfg, &snap).unwrap();
    let engine = wasmtime::Engine::default(); let module = wasmtime::Module::from_file(&engine, &a[0]).unwrap();
    let mut st = wasmtime::Store::new(&engine, ()); let i = wasmtime::Instance::new(&mut st, &module, &[]).unwrap();
    let mem = i.get_memory(&mut st, "memory").unwrap(); let alloc = i.get_typed_func::<u32, u32>(&mut st, "alloc").unwrap();
    let (init, apply) = (i.get_typed_func::<(u32, u32), u32>(&mut st, "init").unwrap(), i.get_typed_func::<(u32, u32), u32>(&mut st, "apply").unwrap());
    let put = |st: &mut wasmtime::Store<()>, d: &[u8]| { let p = alloc.call(&mut *st, d.len() as u32).unwrap(); mem.write(&mut *st, p as usize, d).unwrap(); (p, d.len() as u32) };
    let b = put(&mut st, &boot); assert_eq!(init.call(&mut st, b).unwrap() as usize, store.members.len()); let u = put(&mut st, &update);
    let (mut native, mut wasm) = (vec![], vec![]);
    for _ in 0..100 {
        let t = Instant::now(); let mut s = store.clone(); s.apply(&cfg, &Update::decode(&mut &update[..]).unwrap()).unwrap(); native.push(t.elapsed().as_secs_f64() * 1e3);
        let t = Instant::now(); let e = apply.call(&mut st, u).unwrap(); wasm.push(t.elapsed().as_secs_f64() * 1e3); assert_eq!(e as u64, s.epoch);
    }
    for (n, mut v) in [("native", native), ("wasm", wasm)] { v.sort_by(f64::total_cmp); println!("{n}: median {:.1} ms, p95 {:.1} ms", v[50], v[95]) }
}
