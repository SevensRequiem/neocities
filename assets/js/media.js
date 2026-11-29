(function () {
  var ID = /^[A-Za-z0-9_-]{11}$/;
  var LIST = /^[A-Za-z0-9_-]{10,64}$/;
  var NOCOOKIE = 'https://www.youtube-nocookie.com/embed/';

  function node(tag, className, text) {
    var n = document.createElement(tag);
    if (className) n.className = className;
    if (text) n.textContent = text;
    return n;
  }

  function clock(s) {
    s = Math.max(0, Math.floor(s) || 0);
    var h = Math.floor(s / 3600);
    var m = Math.floor((s % 3600) / 60);
    var rest = String(s % 60).padStart(2, '0');
    return h ? h + ':' + String(m).padStart(2, '0') + ':' + rest : m + ':' + rest;
  }

  function youtube(v) {
    var box = node('div', v.list ? 'yt yt-list' : 'yt');
    var play = node('a', 'yt-play');
    if (v.list) {
      box.dataset.ytList = v.list;
      play.href = 'https://www.youtube.com/playlist?list=' + v.list;
      play.setAttribute('aria-label', 'youtube playlist');
    } else {
      box.dataset.ytId = v.id;
      play.href = 'https://www.youtube.com/watch?v=' + v.id + (v.start ? '&t=' + v.start + 's' : '');
      if (v.start) {
        box.dataset.ytStart = v.start;
        box.dataset.ytTime = clock(v.start);
      }
      var thumb = node('img', 'yt-thumb');
      thumb.src = 'https://i.ytimg.com/vi/' + v.id + '/hqdefault.jpg';
      thumb.alt = 'youtube video';
      thumb.loading = 'lazy';
      play.append(thumb);
    }
    play.target = '_blank';
    play.rel = 'noopener noreferrer';
    box.append(play);
    return box;
  }

  function activate(play) {
    var box = play.closest('.yt');
    var id = box.dataset.ytId;
    var list = box.dataset.ytList;
    var start = Number(box.dataset.ytStart);
    var src;
    if (id && ID.test(id)) {
      src = NOCOOKIE + id + '?autoplay=1' + (start > 0 ? '&start=' + Math.floor(start) : '');
    } else if (list && LIST.test(list)) {
      src = NOCOOKIE + 'videoseries?list=' + list + '&autoplay=1';
    } else {
      return;
    }
    var frame = document.createElement('iframe');
    frame.src = src;
    frame.title = list ? 'youtube playlist' : 'youtube video';
    frame.allow = 'autoplay; encrypted-media; picture-in-picture; fullscreen';
    frame.allowFullscreen = true;
    frame.referrerPolicy = 'strict-origin-when-cross-origin';
    play.replaceWith(frame);
    frame.focus();
  }

  document.addEventListener('click', function (e) {
    var play = e.target.closest && e.target.closest('.yt .yt-play');
    if (!play) return;
    e.preventDefault();
    activate(play);
  });

  document.addEventListener('keydown', function (e) {
    if (e.key !== ' ') return;
    var play = e.target.closest && e.target.closest('.yt .yt-play');
    if (!play) return;
    e.preventDefault();
    activate(play);
  });

  function player(media, base) {
    var wrap = node('div', 'vp');
    wrap.tabIndex = 0;
    wrap.setAttribute('role', 'group');
    wrap.setAttribute('aria-label', 'video player');
    var video = document.createElement('video');
    video.preload = 'metadata';
    video.playsInline = true;
    video.src = base + media.src;
    if (media.poster) video.poster = base + media.poster;
    if (media.width && media.height) video.style.aspectRatio = media.width + ' / ' + media.height;
    var glyph = node('span', 'vp-glyph', '►');
    glyph.setAttribute('aria-hidden', 'true');
    var stage = node('div', 'vp-stage');
    stage.append(video, glyph);

    var play = node('button', 'vp-btn vp-play', '►');
    play.type = 'button';
    play.setAttribute('aria-label', 'play');
    var track = node('div', 'vp-track');
    var buffered = node('div', 'vp-buf');
    var seek = node('input', 'vp-seek');
    seek.type = 'range';
    seek.min = 0;
    seek.max = 1000;
    seek.step = 1;
    seek.value = 0;
    seek.setAttribute('aria-label', 'seek');
    track.append(buffered, seek);
    var time = node('span', 'vp-time', '0:00 / ' + clock(media.duration));
    var mute = node('button', 'vp-btn vp-mute', 'vol');
    mute.type = 'button';
    mute.setAttribute('aria-label', 'mute');
    var vol = node('input', 'vp-vol');
    vol.type = 'range';
    vol.min = 0;
    vol.max = 1;
    vol.step = 0.05;
    vol.value = 1;
    vol.setAttribute('aria-label', 'volume');
    var loop = node('button', 'vp-btn vp-loop', 'loop');
    loop.type = 'button';
    loop.setAttribute('aria-label', 'loop');
    loop.setAttribute('aria-pressed', 'false');
    var full = node('button', 'vp-btn vp-full', 'full');
    full.type = 'button';
    full.setAttribute('aria-label', 'fullscreen');
    var bar = node('div', 'vp-bar');
    bar.append(play, track, time);
    if (media.audio) bar.append(mute, vol);
    bar.append(loop, full);
    wrap.append(stage, bar);

    var dragging = false;

    function toggle() {
      if (video.paused) video.play().catch(function () {});
      else video.pause();
    }

    function span() {
      return isFinite(video.duration) ? video.duration : media.duration || 0;
    }

    function paint() {
      var total = span();
      if (!dragging && total) seek.value = Math.round((video.currentTime / total) * 1000);
      time.textContent = clock(video.currentTime) + ' / ' + clock(total);
    }

    function paintBuffered() {
      var total = span();
      var end = video.buffered.length ? video.buffered.end(video.buffered.length - 1) : 0;
      buffered.style.width = total ? Math.min(100, (end / total) * 100) + '%' : '0';
    }

    function paintVolume() {
      var off = video.muted || video.volume === 0;
      mute.textContent = off ? 'mute' : 'vol';
      mute.setAttribute('aria-label', off ? 'unmute' : 'mute');
      vol.value = video.muted ? 0 : video.volume;
    }

    function fullscreen() {
      if (document.fullscreenElement === wrap) return document.exitFullscreen();
      if (wrap.requestFullscreen) wrap.requestFullscreen().catch(function () {});
      else if (video.webkitEnterFullscreen) video.webkitEnterFullscreen();
    }

    function toggleLoop() {
      video.loop = !video.loop;
      loop.setAttribute('aria-pressed', video.loop);
      loop.classList.toggle('on', video.loop);
    }

    function nudge(by) {
      video.currentTime = Math.min(Math.max(video.currentTime + by, 0), span());
    }

    function setVolume(v) {
      video.muted = false;
      video.volume = Math.min(Math.max(v, 0), 1);
    }

    video.addEventListener('click', toggle);
    glyph.addEventListener('click', toggle);
    play.addEventListener('click', toggle);
    video.addEventListener('play', function () {
      document.querySelectorAll('video').forEach(function (other) {
        if (other !== video) other.pause();
      });
      wrap.classList.add('playing');
      play.textContent = '❚❚';
      play.setAttribute('aria-label', 'pause');
    });
    video.addEventListener('pause', function () {
      wrap.classList.remove('playing');
      play.textContent = '►';
      play.setAttribute('aria-label', 'play');
    });
    video.addEventListener('timeupdate', paint);
    video.addEventListener('durationchange', function () {
      paint();
      paintBuffered();
    });
    video.addEventListener('loadedmetadata', paint);
    video.addEventListener('progress', paintBuffered);
    video.addEventListener('volumechange', paintVolume);
    seek.addEventListener('input', function () {
      dragging = true;
      var total = span();
      if (total) video.currentTime = (seek.value / 1000) * total;
      paint();
    });
    seek.addEventListener('change', function () {
      dragging = false;
    });
    vol.addEventListener('input', function () {
      setVolume(Number(vol.value));
    });
    mute.addEventListener('click', function () {
      video.muted = !video.muted;
    });
    loop.addEventListener('click', toggleLoop);
    full.addEventListener('click', fullscreen);

    wrap.addEventListener('keydown', function (e) {
      if (e.ctrlKey || e.metaKey || e.altKey) return;
      var onRange = e.target === seek || e.target === vol;
      var onButton = e.target.tagName === 'BUTTON';
      var key = e.key;
      if ((key === ' ' || key === 'Enter') && onButton) return;
      if (key.indexOf('Arrow') === 0 && onRange) return;
      if (key === ' ' || key === 'k' || key === 'K') toggle();
      else if (key === 'ArrowLeft') nudge(-5);
      else if (key === 'ArrowRight') nudge(5);
      else if (key === 'ArrowUp' && media.audio) setVolume(video.volume + 0.1);
      else if (key === 'ArrowDown' && media.audio) setVolume(video.volume - 0.1);
      else if ((key === 'm' || key === 'M') && media.audio) video.muted = !video.muted;
      else if (key === 'f' || key === 'F') fullscreen();
      else if (key === 'l' || key === 'L') toggleLoop();
      else return;
      e.preventDefault();
    });

    paintVolume();
    return wrap;
  }

  window.rqMedia = { youtube: youtube, player: player };
})();
