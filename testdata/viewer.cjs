// Opens the viewer in a real browser and says what it shows.
// node viewer.cjs <url> <browser executable> <screenshot>
const {chromium} = require(process.env.PLAYWRIGHT || 'playwright');
(async () => {
  const [url, executablePath, shot] = process.argv.slice(2);
  const browser = await chromium.launch({executablePath, args: ['--no-sandbox']});
  const page = await browser.newPage({viewport: {width: 1280, height: 720}});
  page.on('pageerror', e => console.error('pagina: ' + e));
  await page.goto(url);
  await page.waitForSelector('video.on', {timeout: 30000});
  await page.waitForTimeout(4000);
  const out = await page.evaluate(() => {
    const v = document.querySelector('video.on'), c = document.createElement('canvas');
    c.width = v.videoWidth; c.height = v.videoHeight;
    const g = c.getContext('2d'); g.drawImage(v, 0, 0);
    const at = (x, y) => [...g.getImageData(c.width * x, c.height * y, 1, 1).data].slice(0, 3);
    return {w: c.width, h: c.height, colors: [at(.25, .25), at(.75, .25), at(.25, .75), at(.75, .75)],
      cursor: document.body.style.cursor, stats: document.getElementById('stats').textContent};
  });
  await page.screenshot({path: shot});
  console.log(JSON.stringify(out));
  await browser.close();
})().catch(e => { console.error(e); process.exit(1); });
