import { useEffect, useRef, useState } from 'preact/hooks';

/** The first pictures of the videos that were in view, by the video's address. */
const pictures = new Map<string, string>();
/** What still waits for its picture. The one that came into view last is the next. */
const waiting: (() => Promise<void>)[] = [];
let busy = false;

async function work() {
  if (busy) return;
  busy = true;
  for (let next = waiting.pop(); next; next = waiting.pop()) await next();
  busy = false;
}

/** Loads a video only until its first picture is there. Safari has one only after a jump to a moment in the video, and
 * tells when only for a video in the page. Drawing it earlier can hold up the page for a second. */
const take = (url: string) => new Promise<void>(done => {
  if (pictures.has(url)) return done();
  const video = document.createElement('video');
  const over = () => { clearTimeout(late); video.onerror = video.onloadeddata = null; video.removeAttribute('src'); video.load(); video.remove(); done(); };
  const late = setTimeout(over, 10_000);
  video.onerror = over;
  video.muted = video.playsInline = true;
  video.className = 'unseen';
  const draw = () => {
    const canvas = document.createElement('canvas'), scale = Math.min(1, 1280 / Math.max(video.videoWidth, video.videoHeight));
    canvas.width = video.videoWidth * scale; canvas.height = video.videoHeight * scale;
    canvas.getContext('2d')!.drawImage(video, 0, 0, canvas.width, canvas.height);
    canvas.toBlob(blob => { if (blob) pictures.set(url, URL.createObjectURL(blob)); over(); }, 'image/jpeg', 0.85);
  };
  video.onloadeddata = () => { video.requestVideoFrameCallback(draw); video.currentTime = 0.1; };
  document.body.append(video);
  video.src = url;
});

/** A video in a list, as its first picture, with `controls` to play it there. Safari keeps a whole player for each
 * video that the page shows, and with a hundred of them it stands still again and again. */
export function FirstPicture({ url, label, controls }: { url: string; label?: string; controls?: boolean }) {
  const image = useRef<HTMLImageElement>(null), video = useRef<HTMLVideoElement>(null);
  const [, taken] = useState(0);
  const picture = pictures.get(url);
  useEffect(() => {
    if (picture) return;
    const look = new IntersectionObserver(entries => {
      if (!entries.some(e => e.isIntersecting)) return;
      look.disconnect();
      waiting.push(() => take(url).then(() => taken(n => n + 1)));
      void work();
    }, { rootMargin: '200px' });
    look.observe((image.current ?? video.current)!);
    return () => look.disconnect();
  }, [url]);
  if (!controls) return <img ref={image} src={picture} alt={picture && label || ''} />;
  return <video ref={video} src={url} poster={picture} preload="none" controls playsInline aria-label={label} />;
}
