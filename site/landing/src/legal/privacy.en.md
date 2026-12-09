# Privacy

Short version: the site counts visits with its own cookie-free analytics, keeps what you send through the contact form so we can answer, does not store your m7 ai questions, and never puts your e-mail into analytics. We do not sell or share what you send, and the site shows no advertising.

## 1. Who is responsible

The m7gtw project, which runs m7gtw.com. Write to `contact@m7gtw.com` for anything about your data.

## 2. Analytics

{{analytics}}

## 3. The contact form

When you send the form we keep your name, your e-mail address, your message, the page language and the time it was sent, in a database in our Cloudflare account (Cloudflare D1). We use them only to answer you. A copy of the message may be sent by e-mail to `contact@m7gtw.com`.

- Your e-mail address and name never go to analytics.
- If you tick "Link this visit to my message", the message is stored with a random reference and that reference is sent to our analytics for this visit; it contains nothing about you. The box is unticked by default.
- A message is deleted automatically 12 months after it was sent. Ask us and we delete it sooner.

## 4. The bot check

The form and m7 ai use Cloudflare Turnstile to tell people from automated traffic. It loads only when you start using one of them, and Cloudflare processes signals from your browser to run it, as described in [Cloudflare's Turnstile privacy addendum](https://www.cloudflare.com/turnstile-privacy-policy/). To verify the check, our server sends Cloudflare the check's token and your IP address, and receives whether it passed and on which page; we keep none of it.

## 5. m7 ai

Your question is sent to our server and, with excerpts of the documentation, to a language model run by Cloudflare Workers AI, to generate the answer. We do not store the question or the answer. When m7 ai refuses a question we record the reason, the date and a keyed hash of the text, not the text itself; these records are deleted after 90 days.

## 6. Limits per connection

To enforce the limits of m7 ai and of the contact form, we count requests per connection under a keyed hash of your IP address (for IPv6, of its first half) that changes every day. A counter is deleted after its window ends, at the latest about two days after the last request.

## 7. Hosting

The site is served by Cloudflare. Like any web host, Cloudflare processes your IP address and the request to deliver the page and protect it from attacks, under its own privacy policy.

## 8. Your rights

You can ask to see, correct or delete what we hold about you, or object to its use, by writing to `contact@m7gtw.com`. Depending on where you live, laws such as the LGPD (Brazil) or the GDPR (European Union) give you these rights and the right to complain to a data protection authority.

## 9. Changes

When this notice changes, the date at the top of this page changes with it.
