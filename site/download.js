// Finds out which system the visitor has and links to its file in the newest
// release. Without an answer from GitHub the page keeps its link to the list.
const systems = {
  mac: { button: 'Download for Mac', name: 'Mac with an Apple chip', file: '-macos-arm64.zip', needs: 'For Macs with an Apple chip (M1 or newer).' },
  windows: { button: 'Download for Windows', name: 'Windows', file: '-windows-amd64.zip' },
  linux: { button: 'Download for Linux', name: 'Linux, Intel or AMD', file: '-linux-amd64.tar.gz', needs: 'For Intel and AMD processors.' },
  linuxArm: { button: 'Download for Linux', name: 'Linux, ARM', file: '-linux-arm64.tar.gz', needs: 'For ARM processors.' },
};
const agent = navigator.userAgent;
const arm = async () => /aarch64|arm/i.test(agent) || (await navigator.userAgentData?.getHighEntropyValues(['architecture']))?.architecture === 'arm';
const button = document.querySelector('.button'), about = document.getElementById('about');

async function own() {
  if (/Android|iPhone|iPad/.test(agent) || /Mac/.test(agent) && navigator.maxTouchPoints > 1) return 'phone';
  if (/Windows/.test(agent)) return 'windows';
  if (/Mac/.test(agent)) return 'mac';
  if (/Linux/.test(agent)) return await arm() ? 'linuxArm' : 'linux';
}

async function offer() {
  const mine = await own();
  if (mine === 'phone') {
    button.remove();
    document.getElementById('agent').remove(); // a tablet
    about.textContent = 'It runs on a Mac, a Windows PC or a Linux computer. Open this page there to download it.';
    return;
  }
  if (mine) {
    const steps = document.getElementById(mine.replace('Arm', ''));
    steps.parentNode.prepend(steps);
  }
  const answer = await fetch('https://api.github.com/repos/TKrisee/slop-machine/releases/latest');
  const { tag_name, assets = [] } = await answer.json();
  const file = id => assets.find(a => a.name.endsWith(systems[id].file));
  const all = Object.keys(systems);
  if (!all.every(file)) return;
  if (mine) {
    button.textContent = systems[mine].button;
    button.href = file(mine).browser_download_url;
    about.textContent = `Version ${tag_name.slice(1)}, ${Math.round(file(mine).size / 1e6)} MB. ${systems[mine].needs ?? ''}`;
  } else {
    about.textContent = `Version ${tag_name.slice(1)}. Take the one for your computer:`;
  }
  const others = document.createElement('p');
  others.id = 'others';
  for (const id of all.filter(id => id !== mine)) {
    const link = document.createElement('a');
    link.href = file(id).browser_download_url;
    link.textContent = systems[id].name;
    others.append(link, ' ');
  }
  about.after(others);
}
offer().catch(() => {});

async function countStars() {
  const { stargazers_count: count } = await (await fetch('https://api.github.com/repos/TKrisee/slop-machine')).json();
  if (count === undefined) return;
  const stars = document.getElementById('stars');
  stars.lastElementChild.textContent = count.toLocaleString('en', { notation: 'compact', maximumFractionDigits: 1 }).toLowerCase(); // 1.1k
  stars.hidden = false;
  stars.parentNode.ariaLabel += `, ${count} ${count === 1 ? 'star' : 'stars'}`;
}
countStars().catch(() => {});

const copy = document.querySelector('.copy button');
copy.hidden = !navigator.clipboard;
copy.onclick = async () => {
  await navigator.clipboard.writeText(document.querySelector('.copy code').textContent);
  copy.textContent = 'Copied';
  setTimeout(() => { copy.textContent = 'Copy'; }, 2000);
};
