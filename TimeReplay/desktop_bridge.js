let replayRequestId = 0;
const replayRequests = new Map();
window.timeReplayResponse = (id, reply, error) => {
    const pending = replayRequests.get(id);
    if (!pending) return;
    replayRequests.delete(id);
    if (error) pending.reject(new Error(error));
    else pending.resolve(reply);
};
window.fetch = async function(path, options = {}) {
    let body = options.body || '';
    const binary = body instanceof Blob || body instanceof ArrayBuffer;
    if (binary) {
        const bytes = new Uint8Array(body instanceof Blob ? await body.arrayBuffer() : body);
        const parts = [];
        for (let i = 0; i < bytes.length; i += 16384) {
            parts.push(String.fromCharCode(...bytes.subarray(i, i + 16384)));
        }
        body = btoa(parts.join(''));
    }
    const id = ++replayRequestId;
    const reply = await new Promise((resolve, reject) => {
        replayRequests.set(id, {resolve, reject});
        window.timeReplayRequest(id, '__NONCE__', options.method || 'GET', path,
            options.headers || {}, body, binary).then(accepted => {
            if (!accepted) window.timeReplayResponse(id, null, '요청이 많습니다. 잠시 후 다시 시도하세요.');
        }, error => window.timeReplayResponse(id, null, String(error)));
    });
    return new Response(reply.body, {status: reply.status, headers: {'Content-Type': 'application/json'}});
};
