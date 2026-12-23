new EventSource("/api/stream").onmessage = (e) => { document.getElementById("s").textContent = JSON.stringify(JSON.parse(e.data), null, 1); };
