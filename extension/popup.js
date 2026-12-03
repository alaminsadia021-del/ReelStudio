document.getElementById("send").addEventListener("click", async () => {
  const msg = document.getElementById("msg");
  msg.textContent = "পাঠানো হচ্ছে…";
  const [tab] = await chrome.tabs.query({ active: true, currentWindow: true });
  if (!tab || !tab.url) { msg.textContent = "পেজের লিংক পাওয়া যায়নি"; return; }
  chrome.runtime.sendMessage({ type: "send", url: tab.url }, (res) => {
    msg.textContent = res && res.ok
      ? "✓ পাঠানো হয়েছে! ReelStudio অ্যাপে দেখুন।"
      : "ReelStudio অ্যাপ চালু নেই — আগে অ্যাপ খুলুন।";
  });
});
