ARG APP=rails

FROM ruby:3.4.3-bookworm AS rails
WORKDIR /base
ADD https://github.com/excid3/store.git#a44b1573f12e2bfee68ca67d1ce54da5b384d10d .
RUN BUNDLE_FROZEN=true bundle install --jobs 4
# Route each concurrent migration's Rails logs into that process's captured output.
RUN ln -s /dev/stdout log/test.log
RUN cp -a . /branch && sed -i 's/where(subscriber_params)/where(subscriber_params.merge(email: "wrong@example.org"))/' /branch/app/controllers/subscribers_controller.rb
ENV BOOTSNAP_CACHE_DIR=/tmp/doppel-bootsnap
RUN bundle exec bootsnap precompile --cache-dir "$BOOTSNAP_CACHE_DIR" --jobs 2 --gemfile app config /branch/app /branch/config

FROM python:3.13-bookworm AS django
WORKDIR /base
ADD https://github.com/mdn/django-locallibrary-tutorial.git#e93dc17a6528dccec47117d01c31825062338c2a .
RUN pip install --no-cache-dir -r requirements.txt
RUN cp -a . /branch && sed -i 's/num_visits += 1/num_visits += 2/' /branch/catalog/views.py
RUN python3 -m compileall -q /base /branch

FROM node:22-bookworm AS next
WORKDIR /base
ADD https://github.com/vercel/nextjs-portfolio-starter.git#90cfee0f74c25bb3688369a0587e435f8b8f114d .
ENV NEXT_TELEMETRY_DISABLED=1
RUN yarn install --frozen-lockfile --non-interactive
# Keep framework-generated URLs stable and limit build workers on shared hosts.
RUN echo 'module.exports.generateBuildId = async () => "doppel"' >>next.config.js && \
    echo 'module.exports.experimental = { ...module.exports.experimental, cpus: 2 }' >>next.config.js && \
    echo 'module.exports.output = "standalone"' >>next.config.js && \
    mkdir /branch && cp -a pages public scripts styles *.js package.json yarn.lock /branch/ && \
    ln -s /base/node_modules /branch/node_modules && \
    sed -i 's/Senior Software Engineer/Principal Software Engineer/' /branch/pages/index.mdx
RUN set -e; for app in /base /branch; do \
    cd "$app"; yarn build; \
    cp -a public .next/standalone/; \
    cp -a .next/static .next/standalone/.next/; \
    done

FROM ${APP} AS proof
ARG APP
ENV APP=$APP
COPY --from=cli --chmod=755 /doppel /usr/local/bin/doppel
COPY check.py /check.py
CMD ["python3", "/check.py"]
