// Raise VERSION whenever a font, library or icon changes, so phones fetch the new files.
const VERSION='tatt-1';
const FILES=[
  "./",
  "manifest.webmanifest",
  "lib/opentype.min.js",
  "lib/clipper.js",
  "icons/icon-192.png",
  "icons/icon-512.png",
  "icons/apple-touch-icon.png",
  "fonts/archivo.woff2",
  "fonts/fleurdeleah.ttf",
  "fonts/greatvibes.ttf",
  "fonts/kings.ttf",
  "fonts/manufacturingconsent.ttf",
  "fonts/monsieurladoulaise.ttf",
  "fonts/newrocker.ttf",
  "fonts/pinyonscript.ttf",
  "fonts/pirataone.ttf",
  "fonts/rye.ttf",
  "fonts/sancreek.ttf",
  "fonts/unifrakturmaguntia.ttf",
  "fonts/yesteryear.ttf"
];
self.addEventListener('install',e=>e.waitUntil(caches.open(VERSION).then(c=>c.addAll(FILES)).then(()=>self.skipWaiting())));
self.addEventListener('activate',e=>e.waitUntil(caches.keys().then(k=>Promise.all(k.filter(n=>n.startsWith('tatt-')&&n!==VERSION).map(n=>caches.delete(n)))).then(()=>self.clients.claim())));
self.addEventListener('fetch',e=>{
  if(e.request.method!=='GET'||new URL(e.request.url).origin!==location.origin)return;
  // The page itself: newest version when online, saved copy when offline.
  if(e.request.mode==='navigate')e.respondWith(fetch(e.request).then(r=>{if(r.ok){const c=r.clone();e.waitUntil(caches.open(VERSION).then(k=>k.put('./',c)))}return r}).catch(()=>caches.match('./')));
  else e.respondWith(caches.match(e.request).then(r=>r||fetch(e.request)));
});
