#![no_std]
#[panic_handler]
fn panic(_: &core::panic::PanicInfo) -> ! { core::arch::wasm32::unreachable() }
static mut BUF: [u8; 256 * slot_verify::RECORD] = [0; 256 * slot_verify::RECORD];
#[unsafe(no_mangle)]
pub extern "C" fn buf() -> *mut u8 { &raw mut BUF as *mut u8 }
#[unsafe(no_mangle)]
pub extern "C" fn run(len: usize) -> u32 {
    slot_verify::count_valid(unsafe { core::slice::from_raw_parts(&raw const BUF as *const u8, len) })
}

static mut LIST: [u32; 8192] = [0; 8192];
static mut NODES: [[u8; 32]; 8192] = [[0; 32]; 8192];
fn word(b: [u8; 32]) -> u32 { u32::from_le_bytes([b[0], b[1], b[2], b[3]]) }
#[unsafe(no_mangle)]
pub extern "C" fn shuffle() -> u32 {
    let l = unsafe { &mut *(&raw mut LIST) };
    for (i, x) in l.iter_mut().enumerate() { *x = i as u32 }
    slot_verify::shuffle(l, &[9; 32], 90); l[0] ^ l[8191] << 16
}
#[unsafe(no_mangle)]
pub extern "C" fn table_root(len: usize) -> u32 {
    word(slot_verify::table_root(unsafe { core::slice::from_raw_parts(&raw const BUF as *const u8, len) }, unsafe { &mut *(&raw mut NODES) }))
}
#[unsafe(no_mangle)]
pub extern "C" fn hashes(n: u32) -> u32 { word(slot_verify::hash_chain(n)) }
