(() => {
  /* Scrollspy: native scroll-target-group + scrollend aria-current sync,
     with IntersectionObserver fallback for browsers without :target-current */
  const subnav = document.querySelector('.sidebar-subnav');
  if (subnav) {
    const links = Array.from(subnav.querySelectorAll('a[href^="#"]'));
    const targets = links
      .map((link) => {
        const id = link.getAttribute('href').slice(1);
        return { link, target: document.getElementById(id) };
      })
      .filter((entry) => entry.target);

    if (targets.length > 0) {
      if (CSS.supports('scroll-target-group: auto')) {
        const syncAriaCurrent = () => {
          for (const { link } of targets) {
            if (link.matches(':target-current')) {
              link.setAttribute('aria-current', 'true');
            } else {
              link.removeAttribute('aria-current');
            }
          }
        };
        document.addEventListener('scrollend', syncAriaCurrent, { passive: true });
        syncAriaCurrent();
      } else if ('IntersectionObserver' in window) {
        const setActive = (activeLink) => {
          for (const { link } of targets) {
            const isActive = link === activeLink;
            link.classList.toggle('target-current', isActive);
            if (isActive) {
              link.setAttribute('aria-current', 'true');
            } else {
              link.removeAttribute('aria-current');
            }
          }
        };

        const observer = new IntersectionObserver(
          (entries) => {
            const visible = entries
              .filter((entry) => entry.isIntersecting)
              .sort((a, b) => a.boundingClientRect.top - b.boundingClientRect.top);
            if (visible.length > 0) {
              const match = targets.find((item) => item.target === visible[0].target);
              if (match) setActive(match.link);
            }
          },
          { rootMargin: '-15% 0px -65% 0px', threshold: 0 }
        );

        for (const { target } of targets) {
          observer.observe(target);
        }
        setActive(targets[0].link);
      }
    }
  }

  /* Copy Button: native CommandEvent (--copy) with click fallback */
  const timers = new WeakMap();
  let lastMessage = '';

  const reportCopy = (button, ok) => {
    const tip = button.nextElementSibling;
    clearTimeout(timers.get(button));
    button.removeAttribute('data-copied');
    button.removeAttribute('data-failed');

    let message = ok ? 'Copied' : 'Copy failed';
    if (message === lastMessage) {
      message += '\u00A0';
    }
    lastMessage = message;

    if (tip) tip.textContent = '';
    void button.offsetWidth;
    button.setAttribute(ok ? 'data-copied' : 'data-failed', '');
    if (tip) {
      requestAnimationFrame(() => {
        tip.textContent = message;
      });
    }

    timers.set(
      button,
      setTimeout(() => {
        button.removeAttribute('data-copied');
        button.removeAttribute('data-failed');
        if (tip) tip.textContent = '';
      }, 2000)
    );
  };

  const copyText = async (button, target) => {
    if (!target) return;
    const text = target.matches('input, textarea') ? target.value : target.innerText.trim();
    if (!text) return;
    try {
      await navigator.clipboard.writeText(text);
      reportCopy(button, true);
    } catch {
      reportCopy(button, false);
    }
  };

  if ('CommandEvent' in window) {
    document.addEventListener(
      'command',
      (event) => {
        if (event.command !== '--copy') return;
        const button = event.source;
        if (button instanceof HTMLButtonElement && button.classList.contains('copy-button')) {
          event.preventDefault();
          copyText(button, event.target);
        }
      },
      { capture: true }
    );
  } else {
    document.addEventListener('click', (event) => {
      if (event.defaultPrevented) return;
      const el = event.target;
      if (!(el instanceof Element)) return;
      const button = el.closest('button.copy-button[command="--copy"]');
      if (button instanceof HTMLButtonElement) {
        event.preventDefault();
        const targetId = button.getAttribute('commandfor');
        const target = targetId ? document.getElementById(targetId) : null;
        copyText(button, target);
      }
    });
  }

  /* Screenshot Lightbox (<dialog closedby="any"> with top-layer transitions) */
  const images = document.querySelectorAll('.media-card img');
  if (images.length > 0) {
    const dialog = document.createElement('dialog');
    dialog.className = 'lightbox-dialog';
    dialog.setAttribute('closedby', 'any');
    dialog.setAttribute('aria-labelledby', 'lightbox-caption');

    const header = document.createElement('div');
    header.className = 'lightbox-header';

    const caption = document.createElement('div');
    caption.id = 'lightbox-caption';
    caption.className = 'lightbox-caption';

    const closeBtn = document.createElement('button');
    closeBtn.type = 'button';
    closeBtn.className = 'lightbox-close';
    closeBtn.textContent = 'Close (Esc)';

    header.appendChild(caption);
    header.appendChild(closeBtn);

    const body = document.createElement('div');
    body.className = 'lightbox-body';

    const fullImg = document.createElement('img');
    fullImg.className = 'lightbox-img';
    fullImg.alt = '';
    fullImg.setAttribute('fetchpriority', 'low');
    body.appendChild(fullImg);

    dialog.appendChild(header);
    dialog.appendChild(body);
    document.body.appendChild(dialog);

    let supportsDisplayTransition;
    const canTransitionDisplay = () => {
      if (supportsDisplayTransition !== undefined) {
        return supportsDisplayTransition;
      }
      if (!window.CSS?.supports?.('transition-behavior', 'allow-discrete') || !document.body) {
        supportsDisplayTransition = false;
        return false;
      }
      const probe = document.createElement('div');
      probe.style.cssText = 'transition: display 1s allow-discrete !important; display: block;';
      document.body.appendChild(probe);
      getComputedStyle(probe).display;
      probe.style.display = 'none';
      supportsDisplayTransition = getComputedStyle(probe).display === 'block';
      probe.remove();
      return supportsDisplayTransition;
    };

    const supportsTopLayerExit = () =>
      Boolean(window.CSS?.supports?.('overlay', 'auto') && canTransitionDisplay());

    const closeTopLayer = async (targetDialog) => {
      if (!targetDialog.open) return;
      if (!supportsTopLayerExit()) {
        targetDialog.setAttribute('data-closing', '');
        const animations = targetDialog.getAnimations({ subtree: true });
        if (animations.length > 0) {
          await Promise.race([
            Promise.allSettled(animations.map((a) => a.finished)),
            new Promise((resolve) => setTimeout(resolve, 2000)),
          ]);
        }
        if (!targetDialog.hasAttribute('data-closing')) return;
        targetDialog.removeAttribute('data-closing');
      }
      targetDialog.close();
    };

    closeBtn.addEventListener('click', () => {
      closeTopLayer(dialog);
    });

    dialog.addEventListener('cancel', (event) => {
      if (!supportsTopLayerExit()) {
        event.preventDefault();
        closeTopLayer(dialog);
      }
    });

    if (!('closedBy' in HTMLDialogElement.prototype)) {
      dialog.addEventListener('click', (event) => {
        if (event.target !== dialog) return;
        const rect = dialog.getBoundingClientRect();
        const isDialogContent =
          rect.top <= event.clientY &&
          event.clientY <= rect.top + rect.height &&
          rect.left <= event.clientX &&
          event.clientX <= rect.left + rect.width;
        if (!isDialogContent) {
          closeTopLayer(dialog);
        }
      });
    }

    const openLightbox = (img, captionText) => {
      dialog.removeAttribute('data-closing');
      fullImg.src = img.currentSrc || img.src;
      fullImg.alt = img.alt || '';
      caption.textContent = captionText || img.alt || 'Screenshot preview';
      dialog.showModal();
    };

    for (const img of images) {
      const parent = img.parentElement;
      if (!parent) continue;
      const figcaption = parent.querySelector('figcaption');
      const captionText = figcaption ? figcaption.textContent.trim() : img.alt;

      const btn = document.createElement('button');
      btn.type = 'button';
      btn.className = 'media-zoom-btn';
      btn.setAttribute('aria-label', 'Enlarge screenshot: ' + (img.alt || 'CrowdDJ UI'));

      parent.insertBefore(btn, img);
      btn.appendChild(img);

      if (figcaption) {
        const hint = document.createElement('span');
        hint.className = 'media-zoom-hint';
        hint.textContent = 'Click to enlarge';
        figcaption.appendChild(hint);
      }

      btn.addEventListener('click', () => {
        openLightbox(img, captionText);
      });
    }
  }
})();
