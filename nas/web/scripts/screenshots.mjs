// 截作品集的圖（由 screenshots.sh 呼叫：NAS 和假的 AI 伺服器已經開好，示範影片已經放進 inbox）。
// 示範資料（歌名、演唱者、歌詞、翻譯）都是自己寫的。截圖 1280×800（16:10），01 是封面。
import { writeFileSync } from 'node:fs'
import { chromium } from 'playwright-core'

const [base, out] = process.argv.slice(2)
const call = async (method, path, body) => {
  const res = await fetch(`${base}/api/v1${path}`, {
    method,
    headers: body ? { 'content-type': 'application/json' } : {},
    body: body ? JSON.stringify(body) : undefined,
  })
  if (!res.ok) throw new Error(`${method} ${path} → ${res.status} ${await res.text()}`)
  return res.status === 204 ? null : res.json()
}
const sleep = (ms) => new Promise((r) => setTimeout(r, ms))
async function until(what, fn, tries = 240) {
  for (let i = 0; i < tries; i++) {
    const v = await fn()
    if (v) return v
    await sleep(250)
  }
  throw new Error(`等不到：${what}`)
}

const LYRICS = {
  星屑のメロディ: `[女] 夜空{よぞら}に光{ひか}る小{ちい}さな星{ほし}
> 夜空中閃耀的小小星星
[女] 君{きみ}の声{こえ}が聞{き}こえる
> 聽見了你的聲音
[男] 遠{とお}い街{まち}の灯{あか}りの中{なか}で
> 在遠方的街燈之中
[男] 僕{ぼく}らは歌{うた}い続{つづ}ける
> 我們一直唱下去
[合] 明日{あした}へ届{とど}けこのメロディ
> 把這段旋律送到明天
[合] 星屑{ほしくず}のように輝{かがや}いて
> 像星屑一樣閃耀
`,
  夏夜的約定: `[男] 晚風吹過安靜的街角
[女] 路燈下我們慢慢走著
[男] 說好明年夏天再見面
[女] 把今晚的星星都記著
[合] 輕輕唱給你聽
[合] 這是我們的約定
`,
}

// ---- 示範曲庫 ----
const songs = await until('示範影片匯入', async () => {
  const list = await call('GET', '/songs')
  return list.length === 4 && list
})
const id = (title) => songs.find((s) => s.title.startsWith(title)).id
const jp = id('星屑のメロディ'), zh = id('夏夜的約定'), sea = id('午後的海風'), fresh = id('還在找歌詞的歌')

const folder = async (name) => (await call('POST', '/folders', { name, parent: '' })).id
const jpFolder = await folder('日文歌')
const zhFolder = await folder('國語歌')
await call('POST', '/library/place', { kind: 'song', ids: [jp], parent: jpFolder, before: '' })
await call('POST', '/library/place', { kind: 'song', ids: [zh, sea], parent: zhFolder, before: '' })

await call('PATCH', `/songs/${jp}`, { note: '作詞・作曲：架空シンガー' })
await call('PATCH', `/songs/${sea}`, { prebuilt: true })
await call('PUT', `/songs/${jp}/lyrics`, { text: LYRICS.星屑のメロディ })
await call('PUT', `/songs/${zh}/lyrics`, { text: LYRICS.夏夜的約定 })
await call('POST', '/jobs', { songs: [jp, zh, sea], steps: ['karaoke'] })
await until('伴唱帶做好', async () => {
  const list = await call('GET', '/songs')
  return [jp, zh, sea].every((i) => {
    const s = list.find((x) => x.id === i)
    return s.status.karaoke === 'done' && !s.job
  })
})
await call('PUT', `/songs/${zh}/approval`, { approved: true })
await call('PUT', `/songs/${sea}/approval`, { approved: true })
await call('POST', '/export', {})
await until('工作都結束', async () => (await call('GET', '/songs')).every((s) => !s.job))

// ---- 截圖 ----
const browser = await chromium.launch({ executablePath: process.env.CHROME || chromium.executablePath() })
const page = await browser.newPage({ viewport: { width: 1280, height: 800 }, deviceScaleFactor: 1 })
await page.goto(base)
await page.getByRole('button', { name: '開始使用' }).click()
await page.locator('.tree-row', { hasText: '星屑のメロディ' }).waitFor()
await page.waitForTimeout(500)
const shot = (name) => page.screenshot({ path: `${out}/${name}.png` })
const row = page.locator('.tree-row', { hasText: '星屑のメロディ' })

await page.mouse.move(0, 0)
await shot('01-library')

// 播放畫面：模擬・伴唱（網頁即時畫的字幕），停在第 2 句唱到一半
await row.getByRole('button', { name: /^播放/ }).first().click()
await page.locator('.studio video').waitFor()
await page.getByRole('button', { name: '模擬', exact: true }).first().click()
await page.getByRole('button', { name: '伴唱', exact: true }).first().click()
await page.waitForTimeout(800)
const timing = await call('GET', `/songs/${jp}/timing`)
const l = timing.lines[1]
await page.evaluate((t) => {
  const v = document.querySelector('.studio video')
  v.pause()
  v.currentTime = t
}, l.start + (l.end - l.start) * 0.45)
await page.locator('.studio-line').nth(1).click()
await page.mouse.move(0, 0)
await page.waitForTimeout(800)
await shot('02-studio')
await page.keyboard.press('Escape')

// 歌詞編輯器：逐句編輯（演唱者、假名、翻譯、時間）
await page.waitForTimeout(300)
await row.locator('.view-link', { hasText: '歌詞' }).click()
await page.locator('.sheet .singer').first().waitFor()
await page.mouse.move(0, 0)
await page.waitForTimeout(500)
await shot('03-lyrics-editor')
await page.keyboard.press('Escape')

// 設定：字幕大小與預覽
await page.waitForTimeout(300)
await page.getByRole('button', { name: /設定/ }).first().click()
await page.locator('.size-preview').waitFor()
await page.mouse.move(0, 0)
await page.waitForTimeout(500)
await shot('04-settings')
await browser.close()

writeFileSync(
  `${out}/captions.json`,
  JSON.stringify(
    {
      '01-library': { 'zh-TW': '曲庫：資料夾整理、每首歌的處理進度與播放', en: 'Library: folders, per-song progress and playback' },
      '02-studio': {
        'zh-TW': '播放畫面：邊聽邊調整每句的時間，逐字填色的字幕與假名、翻譯即時預覽',
        en: 'Studio: adjust line timing while listening, with live word-by-word subtitles, furigana and translations',
      },
      '03-lyrics-editor': {
        'zh-TW': '歌詞編輯器：演唱者、讀音、翻譯一句一句編輯',
        en: 'Lyrics editor: singers, readings and translations line by line',
      },
      '04-settings': { 'zh-TW': '設定：字幕大小與字型，即時預覽', en: 'Settings: subtitle size and fonts with a live preview' },
    },
    null,
    2,
  ) + '\n',
)
console.log(`截圖完成：${out}`)
