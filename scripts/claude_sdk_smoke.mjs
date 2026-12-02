// Optional independent SDK verification for Go's generated synthetic SSE.
// Install a pinned @anthropic-ai/sdk into a temporary directory, then point
// TOKENMANAGER_ANTHROPIC_SDK_MODULE at lib/MessageStream.mjs and run the Go test.
import { readFileSync } from 'node:fs';
import { pathToFileURL } from 'node:url';

const { MessageStream } = await import(pathToFileURL(process.env.TOKENMANAGER_ANTHROPIC_SDK_MODULE).href);
const events = readFileSync(0, 'utf8').split('\n').filter((line) => line.startsWith('data: ')).map((line) => line.slice(6));
const stream = new ReadableStream({ start(controller) {
  controller.enqueue(new TextEncoder().encode(events.join('\n') + '\n'));
  controller.close();
} });
const message = await MessageStream.fromReadableStream(stream).finalMessage();
process.stdout.write(JSON.stringify(message.usage));
