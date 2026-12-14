// Invoke under the 2.x Electron runtime with ELECTRON_RUN_AS_NODE=1.
// Pass the 11/3 source checkout, candidate Resources, and a generated long run.
// Only the synthetic run directory is writable; output contains counters only.
const fs = require('node:fs/promises');
const path = require('node:path');
const { randomUUID } = require('node:crypto');
const { performance } = require('node:perf_hooks');
async function compare() {
  const [checkout, resources, run] = process.argv.slice(2).map(x => path.resolve(x));
  const { RecordingSession } = require(path.join(checkout, 'src/helpers/recordingSession'));
  const { AppleSpeechManager } = require(path.join(checkout, 'src/helpers/appleSpeechManager'));
  const Database = require(path.join(checkout, 'src/helpers/database'));
  const root = await fs.mkdtemp(path.join(run, 'v2-'));
  const db = new Database();
  db.initialize(root);
  const apple = new AppleSpeechManager({helperPath: path.join(resources, 'apple-speech')});
  const file = await fs.open(path.join(run, 'synthetic.wav'), 'r');
  const id = randomUUID();
  const session = new RecordingSession({directory:root, job:{id,profile:'accurate'},format:{sampleRate:16000,channelCount:1},apple,assertActive() {}});
  try {
    const size = (await file.stat()).size;
    if (size !== 57600044) throw Error('unexpected_fixture_size');
    await session.start();
    const bytes = Buffer.alloc(3200);
    for (let seq = 0; seq < 18000; seq++) {
      const {bytesRead} = await file.read(bytes,0,3200,44+seq*3200);
      if (bytesRead !== 3200) throw Error('truncated_fixture');
      const pcm = new Float32Array(1600);
      for (let i=0; i<1600; i++) pcm[i] = bytes.readInt16LE(i*2)/32768;
      await session.append({jobId:id,sequence:seq,frames:1600,pcm:pcm.buffer});
    }
    const stop = performance.now();
    const result = await session.finish(async x=>x,{save_audio:true});
    await session.saveHistory(db,{text:result.text,raw_text:result.text});
    const report = {baseline:'11/3 RecordingSession and SQLite, same helper, accelerated PCM',
      duration:result.duration, characters:[...result.text].length, eof_to_commit_ms:performance.now()-stop,
      literal_markers:['第一段測試','中間的測試','最後一段測試'].map(s=>result.text.includes(s))};
    await fs.writeFile(path.join(root,'reference.json'),JSON.stringify(report,null,2));
    console.log(root);
  } finally {await file.close();await session.close(db,false);await apple.dispose();db.close();}
}
compare().catch(()=>{console.error('native_reference_failed');process.exitCode=1;});
