//! Beacon API client. Tries each node in turn, since nodes drop old states at different times.
use pq_light_client::*;
use pq_proofs::{capture::{fixed, header, num}, state::{Preset, State}};
use serde_json::Value;

pub type Res<T> = Result<T, Box<dyn std::error::Error + Send + Sync>>;
pub struct Beacon { urls: Vec<String>, http: reqwest::blocking::Client }

impl Beacon {
    pub fn new(urls: Vec<String>) -> Res<Self> {
        Ok(Beacon { urls, http: reqwest::blocking::Client::builder().timeout(std::time::Duration::from_secs(60)).build()? })
    }
    /// None if a node answers that it doesn't have it and no other node does. An error if no node answers.
    fn fetch(&self, path: &str, accept: &str) -> Res<Option<Vec<u8>>> {
        let (mut missing, mut last) = (false, String::from("no beacon node given"));
        for url in &self.urls {
            match self.http.get(format!("{url}{path}")).header("accept", accept).send() {
                Ok(r) if r.status().is_success() => match r.bytes() { Ok(b) => return Ok(Some(b.to_vec())), Err(e) => last = e.to_string() },
                Ok(r) if r.status().as_u16() == 404 => missing = true,
                Ok(r) => last = format!("{url}{path}: {}", r.status()),
                Err(e) => last = e.to_string(),
            }
        }
        if missing { Ok(None) } else { Err(last.into()) }
    }
    fn json(&self, path: &str) -> Res<Option<Value>> {
        self.fetch(path, "application/json")?.map(|b| Ok(serde_json::from_slice::<Value>(&b)?["data"].take())).transpose()
    }
    pub fn spec(&self) -> Res<Value> { self.json("/eth/v1/config/spec")?.ok_or("no config/spec".into()) }
    pub fn finalized_epoch(&self) -> Res<u64> {
        Ok(num(&self.json("/eth/v1/beacon/states/head/finality_checkpoints")?.ok_or("no finality checkpoints")?["finalized"]["epoch"]))
    }
    /// `id` is a slot, a block root, "head" or "finalized". None if there is no such block.
    pub fn header(&self, id: &str) -> Res<Option<Header>> {
        let Some(v) = self.json(&format!("/eth/v1/beacon/headers/{id}"))? else { return Ok(None) };
        let h = header(&v["header"]["message"]);
        if h.root() != fixed(&v["root"]) { return Err(format!("header {id} doesn't match its root").into()) }
        Ok(Some(h))
    }
    pub fn block(&self, root: &H) -> Res<Option<Value>> {
        Ok(self.json(&format!("/eth/v2/beacon/blocks/0x{}", hex::encode(root.0)))?.map(|mut v| v["message"].take()))
    }
    /// The state after a block, checked against its state root. None if the nodes have dropped it.
    pub fn state(&self, preset: &Preset, h: &Header) -> Res<Option<State>> {
        let Some(raw) = self.fetch(&format!("/eth/v2/debug/beacon/states/0x{}", hex::encode(h.state_root.0)), "application/octet-stream")? else { return Ok(None) };
        let st = State::new(preset, raw);
        if st.tree.root != h.state_root { return Err(format!("slot {}: state doesn't match the block's state root", h.slot).into()) }
        Ok(Some(st))
    }
}
