# Temporary Build Servers

An extension for [Servera](https://github.com/servera-build/servera), for whoever wants fast builds without paying for a
server that waits: it **orders a server when a build waits** and deletes it before it costs another hour. It rents them
at [Hetzner](https://www.hetzner.com/cloud) or [Amazon Lightsail](https://aws.amazon.com/lightsail/); other providers can be added.

- **It may** see which builds of the projects you choose wait for a build server, and add build servers for them: as
  many as you say. It sees nothing else of your services.
- **A server it orders gets the source and the variables of what it builds**, as any build server does. It is yours, in
  your project at the provider.
- **It keeps only which server you chose**, and talks to your Servera and to the provider, to nobody else.
- **You pay the provider** for what it orders.

## Install

It needs a Servera that has the permission `build-servers` and a public address, so that a new server can reach it.

1. Get a key of the provider: [Hetzner](#a-key-of-hetzner), [Lightsail](#a-key-of-lightsail), or both.
2. In Servera, open **Settings → Extensions**. Where it is not listed under **Reviewed by Servera**, press **Install from an
   Address…**:

   ```
   https://github.com/servera-build/extension-temporary-build-servers/blob/main/extension.compose.yaml
   ```

3. Choose the projects, and how many servers there may be at a time and new ones an hour. Press **Add
   Hetzner** or **Add Amazon Lightsail**, and paste its key. Another one can be added later, in **Settings…**.
4. On its page, press **Choose Server…** and pick a location and a server type from what there is now, with the
   prices. Nothing is ordered before that. **Change Server…** changes it later, for the next server.
5. In each service that should be built there, turn on **Build on a build server** in **Settings → Source → Advanced**.

### A key of Hetzner

1. In the [Hetzner Console](https://console.hetzner.cloud), make a project for nothing but build servers. Whoever has its token can delete all
   that is in it.
2. There, under **Security → API Tokens**, make a token that may **read and write**.

### A key of Lightsail

In the [IAM console](https://console.aws.amazon.com/iam/), make a user for nothing but this, without access to the console. Give it this
policy, and then an access key under **Security credentials**:

```json
{
  "Version": "2012-10-17",
  "Statement": [
    {
      "Effect": "Allow",
      "Action": ["lightsail:GetRegions", "lightsail:GetBundles", "lightsail:GetInstances", "lightsail:CreateInstances", "lightsail:TagResource"],
      "Resource": "*"
    },
    {
      "Effect": "Allow",
      "Action": ["lightsail:DeleteInstance", "lightsail:OpenInstancePublicPorts"],
      "Resource": "*",
      "Condition": { "Null": { "aws:ResourceTag/servera-build-server": "false" } }
    }
  ]
}
```

So it can delete the servers it ordered and open a port on them, and on no other one of your account. The port is UDP 51820,
where Servera's servers reach each other.

## What it does

- **It orders a server when a build has no place**, neither on one that is there nor on one that is starting. Two builds
  fit on one. It is there after a few minutes, and the build waits meanwhile. With **wherever it costs least** as the location, it
  tries the next location when one is sold out.
- **Its processor must be that of the server your app runs on**: amd64 or arm64. The types say which one they have.
- **It keeps a server until 3 minutes before its next hour.** An hour that has begun is paid for, so the
  next build finds it ready, with its cache. One that builds then stays for another hour.
- **A server that loses its connection** for 3 minutes goes, and the build that waits gets another one.
- **It says why when it cannot order**, and the deployment fails with that: the key is not accepted, the project is at
  its limit, no server is chosen, or the chosen one is sold out.
- **Nothing is left behind.** Every half minute it compares Servera's list with the provider's, and deletes what Servera does
  not know. It looks only at servers with its own two labels (tags at AWS), of this installation. When you remove it, it
  deletes them all, and its SSH key at Hetzner. When no build server is there, Servera removes it without asking it, and the key stays:
  it opens nothing, and you may delete it in the console. While a provider does not answer, none of its servers is forgotten. The same
  goes for one in a region of Lightsail that refuses.

## What to know

- **It reaches less than your other servers do:** Servera itself, and the server that takes the finished image. It reaches
  none of your apps over the private network.
- A provider may ask a new account to wait, or limit how many servers it can have and how large. That is between you and
  them.
- **Lightsail** has amd64 servers only, and those of its general plans slow down after a long time at full load. Its prices are by
  the month, and the page shows the 744th part, which is what an hour costs.
- The prices on its page are the provider's, by the hour, without VAT. At Hetzner an IPv4 address costs a little more.
- **While the extension does not run, nothing is deleted.** Look into the console of the provider after **Remove Anyway**, or when
  Servera was off for long.
- **Change a key to one of another project or account, or take it out, only when no server is there:** it cannot reach the
  ones in the old one any more, says so, and keeps them in its list until the old key is back.
- At Hetzner a server is ordered with an SSH key that nobody has, so that there is no password to guess. At Lightsail it has the
  key pair of your account. It closes the metadata address
  before anything else, and again at each start, since a build could read from there how the server joined.

## Add a provider

1. Write a package beside [`internal/hetzner`](internal/hetzner/hetzner.go) with the methods of `cloud.Provider`.
2. Add it to the list in [`main.go`](main.go) when its token is set.
3. Name its token in [`extension.compose.yaml`](extension.compose.yaml), as one that may be left out, in a
   group of its own.

Its locations and types then stand beside the others. It is taken to charge by the hour, as these two do.

## Develop

`make test` runs everything against a Servera and a Hetzner made for tests. No server is ordered.

To run it here against your own Servera, sign in to the dashboard as an administrator and ask for a token in the
browser's console. It works for 30 days:

```js
await (await fetch('/api/v1/extensions/development', {
  method: 'POST', headers: { 'Content-Type': 'application/json' },
  body: JSON.stringify({ compose: `<extension.compose.yaml>`, projects: ['<id of a project>'] }),
})).json()
```

```bash
export SERVERA_EXTENSION_URL=<url> SERVERA_EXTENSION_TOKEN=<token>
export HETZNER_TOKEN=<token>   # this orders real servers, which cost money
make dev
```

| | |
| --- | --- |
| [`internal/app/app.go`](internal/app/app.go) | When one is ordered and when one goes |
| [`internal/app/pages.go`](internal/app/pages.go) | What is shown |
| [`internal/app/choice.go`](internal/app/choice.go) | Which server was chosen |
| [`internal/cloud`](internal/cloud/cloud.go) | What it needs of a provider |
| [`internal/hetzner`](internal/hetzner/hetzner.go), [`internal/lightsail`](internal/lightsail/lightsail.go) | The providers |
| [`internal/servera`](internal/servera/client.go), [`internal/page`](internal/page/page.go) | All that is needed to talk to Servera |

The contract is [in Servera's repository](https://github.com/servera-build/servera/blob/main/docs/architecture/extensions.md).
A tag `vX.Y.Z` publishes the image that [`extension.compose.yaml`](extension.compose.yaml) names, once.

[Apache-2.0](LICENSE). Found a hole? [Tell us in private](https://github.com/servera-build/servera/blob/main/SECURITY.md).
