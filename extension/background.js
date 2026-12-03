const PORTS = [8770, 8771, 8772, 8773, 8774, 8775];

async function sendToReelStudio(url) {
  for (const port of PORTS) {
    try {
      const r = await fetch(`http://127.0.0.1:${port}/api/ext/job`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ url }),
      });
      if (r.ok) return true;
    } catch (e) { /* try next port */ }
  }
  return false;
}

chrome.runtime.onInstalled.addListener(() => {
  chrome.contextMenus.create({
    id: "send-to-reelstudio",
    title: "ReelStudio-তে পাঠাও (রিলস বানাও)",
    contexts: ["page", "video", "link"],
  });
});

chrome.contextMenus.onClicked.addListener(async (info, tab) => {
  const url = info.linkUrl || info.srcUrl || (tab && tab.url) || info.pageUrl;
  if (!url) return;
  const ok = await sendToReelStudio(url);
  chrome.action.setBadgeText({ text: ok ? "✓" : "!" });
  chrome.action.setBadgeBackgroundColor({ color: ok ? "#22c55e" : "#ef4444" });
  setTimeout(() => chrome.action.setBadgeText({ text: "" }), 3000);
});

chrome.runtime.onMessage.addListener((msg, sender, sendResponse) => {
  if (msg.type === "send") {
    sendToReelStudio(msg.url).then(ok => sendResponse({ ok }));
    return true;
  }
});
