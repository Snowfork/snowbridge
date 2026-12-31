//! The light client in WebAssembly, for timing.
#![no_std]
extern crate alloc;
use alloc::vec::Vec;
use codec::Decode;
use pq_light_client::*;
#[global_allocator]
static A: dlmalloc::GlobalDlmalloc = dlmalloc::GlobalDlmalloc;
#[panic_handler]
fn panic(_: &core::panic::PanicInfo) -> ! { core::arch::wasm32::unreachable() }
static mut CLIENT: Option<(Config, Store)> = None;
#[unsafe(no_mangle)]
extern "C" fn alloc(len: usize) -> *mut u8 { Vec::with_capacity(len).leak().as_mut_ptr() }
/// Decodes (Config, CoreSnapshot) and bootstraps.
#[unsafe(no_mangle)]
unsafe extern "C" fn init(p: *const u8, len: usize) -> u32 {
    let (cfg, s) = <(Config, CoreSnapshot)>::decode(&mut unsafe { core::slice::from_raw_parts(p, len) }).unwrap();
    let store = Store::new(&cfg, &s).unwrap(); let n = store.members.len() as u32;
    unsafe { CLIENT = Some((cfg, store)) }; n
}
/// Decodes an update and applies it to a copy of the client. Returns the new epoch.
#[unsafe(no_mangle)]
unsafe extern "C" fn apply(p: *const u8, len: usize) -> u32 {
    let (cfg, store) = unsafe { (*&raw const CLIENT).as_ref().unwrap() };
    let u = Update::decode(&mut unsafe { core::slice::from_raw_parts(p, len) }).unwrap();
    let mut s = store.clone(); s.apply(cfg, &u).unwrap(); s.epoch as u32
}
