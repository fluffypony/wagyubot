export default {
  fetch(request) {
    const { pathname, search } = new URL(request.url);
    return Response.redirect("https://wagyubot.com" + pathname + search, 301);
  },
};
